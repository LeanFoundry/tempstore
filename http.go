package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

//go:embed web/*
var assets embed.FS

const multipartOverhead int64 = 64 << 10

type application struct {
	config config
	store  *store
}

func newHandler(c config, s *store) http.Handler {
	a := &application{config: c, store: s}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"default_ttl_seconds": c.defaultTTL.Seconds(), "max_ttl_seconds": c.maxTTL.Seconds(),
			"max_file_size": c.maxFileSize, "authentication_required": c.uploadToken != "",
		})
	})
	mux.HandleFunc("POST /api/files", a.upload)
	mux.HandleFunc("GET /f/{id}/{filename}", a.download)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		name, contentType := "", ""
		switch r.URL.Path {
		case "/":
			name, contentType = "index.html", "text/html; charset=utf-8"
		case "/app.js":
			name, contentType = "app.js", "text/javascript; charset=utf-8"
		case "/style.css":
			name, contentType = "style.css", "text/css; charset=utf-8"
		default:
			fail(w, http.StatusNotFound, "not found")
			return
		}
		data, err := assets.ReadFile("web/" + name)
		if err != nil {
			a.internalError(w, err)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Write(data)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data: blob:; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		mux.ServeHTTP(w, r)
	})
}

func (a *application) upload(w http.ResponseWriter, r *http.Request) {
	c := a.config
	if c.uploadToken != "" {
		expected := sha256.Sum256([]byte("Bearer " + c.uploadToken))
		provided := sha256.Sum256([]byte(r.Header.Get("Authorization")))
		if subtle.ConstantTimeCompare(expected[:], provided[:]) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			fail(w, http.StatusUnauthorized, "a valid upload token is required")
			return
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, c.maxFileSize+multipartOverhead)
	reader, err := r.MultipartReader()
	if err != nil {
		fail(w, http.StatusBadRequest, "expected multipart/form-data with a file field")
		return
	}
	staging, err := os.MkdirTemp(a.store.root, ".upload-")
	if err != nil {
		a.internalError(w, err)
		return
	}
	defer os.RemoveAll(staging)
	var filename string
	var size int64
	ttl := c.defaultTTL
	seenFile, seenTTL := false, false
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			uploadReadError(w, err)
			return
		}
		switch part.FormName() {
		case "file":
			if seenFile || part.FileName() == "" {
				fail(w, http.StatusBadRequest, "provide exactly one named file")
				return
			}
			seenFile = true
			filename = safeFilename(part.FileName())
			f, err := os.OpenFile(filepath.Join(staging, "content"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				a.internalError(w, err)
				return
			}
			size, err = io.Copy(f, io.LimitReader(part, c.maxFileSize+1))
			if err != nil {
				f.Close()
				uploadReadError(w, err)
				return
			}
			if size > c.maxFileSize {
				f.Close()
				fail(w, http.StatusRequestEntityTooLarge, "file exceeds the maximum upload size")
				return
			}
			syncErr, closeErr := f.Sync(), f.Close()
			if err := errors.Join(syncErr, closeErr); err != nil {
				a.internalError(w, err)
				return
			}
		case "expires_in":
			if seenTTL || part.FileName() != "" {
				fail(w, http.StatusBadRequest, "provide expires_in only once as a text field")
				return
			}
			seenTTL = true
			value, err := io.ReadAll(io.LimitReader(part, 1025))
			if err != nil {
				uploadReadError(w, err)
				return
			}
			if len(value) > 1024 {
				fail(w, http.StatusBadRequest, "expires_in is too long")
				return
			}
			ttl, err = time.ParseDuration(strings.TrimSpace(string(value)))
			if err != nil || ttl <= 0 || ttl > c.maxTTL {
				fail(w, http.StatusBadRequest, fmt.Sprintf("expires_in must be a positive duration no greater than %s (e.g. 30m, 24h, 168h)", c.maxTTL))
				return
			}
		default:
			fail(w, http.StatusBadRequest, "only file and expires_in fields are accepted")
			return
		}
	}
	if !seenFile {
		fail(w, http.StatusBadRequest, "file is required")
		return
	}
	id, err := newID()
	if err != nil {
		a.internalError(w, err)
		return
	}
	obj := object{ID: id, Filename: filename, Size: size, ExpiresAt: time.Now().UTC().Add(ttl)}
	if err := a.store.commit(staging, obj); err != nil {
		a.internalError(w, err)
		return
	}
	downloadURL := c.publicURL + "/f/" + id + "/" + url.PathEscape(filename)
	w.Header().Set("Location", downloadURL)
	writeJSON(w, http.StatusCreated, struct {
		object
		URL string `json:"url"`
	}{obj, downloadURL})
}

func (a *application) download(w http.ResponseWriter, r *http.Request) {
	obj, err := a.store.metadata(r.PathValue("id"))
	if err != nil || r.PathValue("filename") != obj.Filename || !time.Now().Before(obj.ExpiresAt) {
		fail(w, http.StatusNotFound, "file not found or expired")
		return
	}
	f, err := os.Open(filepath.Join(a.store.root, obj.ID, "content"))
	if err != nil {
		fail(w, http.StatusNotFound, "file not found or expired")
		return
	}
	defer f.Close()
	if !time.Now().Before(obj.ExpiresAt) {
		fail(w, http.StatusNotFound, "file not found or expired")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": obj.Filename}))
	// Zero modtime prevents conditional 304s from reusing an expired cached response.
	http.ServeContent(w, r, obj.Filename, time.Time{}, f)
}

func safeFilename(name string) string {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	var out strings.Builder
	for _, r := range name {
		if unicode.IsControl(r) {
			continue
		}
		if out.Len()+len(string(r)) > 240 {
			break
		}
		out.WriteRune(r)
	}
	name = strings.TrimSpace(out.String())
	if name == "" || name == "." || name == ".." {
		return "file"
	}
	return name
}

func uploadReadError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		fail(w, http.StatusRequestEntityTooLarge, "upload exceeds the maximum request size")
		return
	}
	fail(w, http.StatusBadRequest, "invalid or interrupted multipart upload")
}

func (a *application) internalError(w http.ResponseWriter, err error) {
	log.Printf("storage error: %v", err)
	fail(w, http.StatusInternalServerError, "unable to store file")
}

func fail(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}
