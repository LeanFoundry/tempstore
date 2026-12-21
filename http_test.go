package main

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testApplication(t *testing.T, token string, limit int64) (config, *store, http.Handler) {
	t.Helper()
	c := config{dataDir: t.TempDir(), defaultTTL: time.Hour, maxTTL: 24 * time.Hour, maxFileSize: limit, uploadToken: token}
	s, err := openStore(c.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	return c, s, newHandler(c, s)
}

func multipartRequest(t *testing.T, filename string, content []byte, fields [][2]string, ttlFirst bool) *http.Request {
	t.Helper()
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	writeFields := func() {
		for _, field := range fields {
			if err := m.WriteField(field[0], field[1]); err != nil {
				t.Fatal(err)
			}
		}
	}
	if ttlFirst {
		writeFields()
	}
	if filename != "" {
		part, err := m.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if !ttlFirst {
		writeFields()
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/files", &body)
	r.Header.Set("Content-Type", m.FormDataContentType())
	return r
}

func uploadObject(t *testing.T, handler http.Handler, req *http.Request) (object, string) {
	t.Helper()
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", w.Code, w.Body.String())
	}
	var result struct {
		object
		URL string `json:"url"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result.object, result.URL
}

func TestBinaryRoundTripAndPersistence(t *testing.T) {
	c, _, h := testApplication(t, "", 1024)
	content := []byte{0, 255, 1, 2, 3, '\n', 128}
	obj, link := uploadObject(t, h, multipartRequest(t, `..\archive # 日本.zip`, content, [][2]string{{"expires_in", "2h"}}, false))
	if obj.Filename != "archive # 日本.zip" || obj.Size != int64(len(content)) {
		t.Fatalf("incorrect metadata: %+v", obj)
	}
	if delta := time.Until(obj.ExpiresAt); delta < 119*time.Minute || delta > 2*time.Hour {
		t.Fatalf("incorrect expiration: %s", delta)
	}
	// Reopen from disk to prove there is no in-memory index required after restart.
	s, err := openStore(c.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	h = newHandler(c, s)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, link, nil))
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), content) {
		t.Fatalf("download: %d %x", w.Code, w.Body.Bytes())
	}
	if w.Header().Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment;") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unsafe download headers: %v", w.Header())
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodHead, link, nil))
	if w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Content-Length") != "7" {
		t.Fatalf("HEAD: %d %v", w.Code, w.Header())
	}
	r := httptest.NewRequest(http.MethodGet, link, nil)
	r.Header.Set("Range", "bytes=1-3")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 206 || !bytes.Equal(w.Body.Bytes(), content[1:4]) {
		t.Fatalf("range: %d %x", w.Code, w.Body.Bytes())
	}
}

func TestExpiryDeniedBeforeCleanup(t *testing.T) {
	_, s, h := testApplication(t, "", 1024)
	obj, link := uploadObject(t, h, multipartRequest(t, "payload.html", []byte("<script>alert(1)</script>"), nil, false))
	obj.ExpiresAt = time.Now().Add(-time.Second)
	data, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.root, obj.ID, "metadata.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, link, nil))
		if w.Code != 404 {
			t.Fatalf("expired %s returned %d", method, w.Code)
		}
	}
	if _, err := os.Stat(filepath.Join(s.root, obj.ID, "content")); err != nil {
		t.Fatalf("test requires bytes to still exist before cleanup: %v", err)
	}
	s.cleanup(time.Now())
	if _, err := os.Stat(filepath.Join(s.root, obj.ID)); !os.IsNotExist(err) {
		t.Fatalf("expired object was not reclaimed: %v", err)
	}
}

func TestInvalidUploadsLeaveNoObjects(t *testing.T) {
	for _, tc := range []struct {
		name, filename, content string
		fields                  [][2]string
		want                    int
	}{
		{"oversized", "a.bin", "123456789", nil, 413},
		{"missing file", "", "", nil, 400},
		{"zero expiry", "a", "1", [][2]string{{"expires_in", "0s"}}, 400},
		{"negative expiry", "a", "1", [][2]string{{"expires_in", "-1h"}}, 400},
		{"excessive expiry", "a", "1", [][2]string{{"expires_in", "25h"}}, 400},
		{"invalid expiry", "a", "1", [][2]string{{"expires_in", "tomorrow"}}, 400},
		{"duplicate expiry", "a", "1", [][2]string{{"expires_in", "1h"}, {"expires_in", "2h"}}, 400},
		{"unknown field", "a", "1", [][2]string{{"unknown", "x"}}, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, s, h := testApplication(t, "", 8)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, multipartRequest(t, tc.filename, []byte(tc.content), tc.fields, false))
			if w.Code != tc.want {
				t.Fatalf("got %d: %s", w.Code, w.Body.String())
			}
			entries, err := os.ReadDir(s.root)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("failed upload left files: %v", entries)
			}
		})
	}
}

func TestAuthAndTTLBeforeFile(t *testing.T) {
	c, s, _ := testApplication(t, "secret", 8)
	c.publicURL = "https://files.example.com"
	h := newHandler(c, s)
	for _, token := range []string{"", "Bearer wrong"} {
		r := multipartRequest(t, "empty.txt", nil, nil, true)
		r.Header.Set("Authorization", token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 401 {
			t.Fatalf("unauthorized upload: %d", w.Code)
		}
	}
	r := multipartRequest(t, "empty.txt", nil, [][2]string{{"expires_in", "30m"}}, true)
	r.Header.Set("Authorization", "Bearer secret")
	obj, link := uploadObject(t, h, r)
	if obj.Size != 0 || !strings.HasPrefix(link, "https://files.example.com/f/") {
		t.Fatalf("empty file or public URL incorrect: %+v %s", obj, link)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, link, nil))
	body, err := io.ReadAll(w.Result().Body)
	if err != nil || w.Code != 200 || len(body) != 0 {
		t.Fatalf("public empty download: %d %q %v", w.Code, body, err)
	}
}
