package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type object struct {
	ID        string    `json:"id"`
	Filename  string    `json:"filename"`
	Size      int64     `json:"size"`
	ExpiresAt time.Time `json:"expires_at"`
}

type store struct{ root string }

func openStore(root string) (*store, error) {
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	s := &store{root: root}
	// A single process owns the volume. Staging directories are never public.
	if err := s.eachEntry(func(name string) {
		if strings.HasPrefix(name, ".upload-") {
			if err := os.RemoveAll(filepath.Join(root, name)); err != nil {
				log.Printf("remove interrupted upload: %v", err)
			}
		}
	}); err != nil {
		return nil, err
	}
	return s, nil
}

func validID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func newID() (string, error) {
	var bytes [24]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(bytes[:]), nil
}

func (s *store) metadata(id string) (object, error) {
	var obj object
	if !validID(id) {
		return obj, os.ErrNotExist
	}
	f, err := os.Open(filepath.Join(s.root, id, "metadata.json"))
	if err != nil {
		return obj, err
	}
	defer f.Close()
	if err := json.NewDecoder(io.LimitReader(f, 8192)).Decode(&obj); err != nil {
		return obj, err
	}
	if obj.ID != id || obj.ExpiresAt.IsZero() {
		return obj, errors.New("invalid object metadata")
	}
	return obj, nil
}

func (s *store) commit(staging string, obj object) error {
	data, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(staging, "metadata.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	syncErr := f.Sync()
	closeErr := f.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}
	// Both content and metadata become visible together, on the same filesystem.
	return os.Rename(staging, filepath.Join(s.root, obj.ID))
}

func (s *store) eachEntry(visit func(string)) error {
	dir, err := os.Open(s.root)
	if err != nil {
		return err
	}
	defer dir.Close()
	for {
		names, err := dir.Readdirnames(128)
		for _, name := range names {
			visit(name)
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (s *store) cleanup(now time.Time) {
	err := s.eachEntry(func(id string) {
		if !validID(id) {
			return
		}
		obj, err := s.metadata(id)
		if err != nil {
			log.Printf("read metadata during cleanup for %s: %v", id, err)
			return
		}
		if !now.Before(obj.ExpiresAt) {
			if err := os.RemoveAll(filepath.Join(s.root, id)); err != nil {
				log.Printf("remove expired object %s: %v", id, err)
			}
		}
	})
	if err != nil {
		log.Printf("cleanup: %v", err)
	}
}
