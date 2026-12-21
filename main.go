package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type config struct {
	addr, dataDir, publicURL, uploadToken string
	defaultTTL, maxTTL, cleanupInterval   time.Duration
	maxFileSize                           int64
}

func loadConfig() (config, error) {
	c := config{addr: env("ADDR", ":8080"), dataDir: env("DATA_DIR", "./data"), publicURL: strings.TrimRight(os.Getenv("PUBLIC_URL"), "/"), uploadToken: os.Getenv("UPLOAD_TOKEN")}
	for _, setting := range []struct {
		key, fallback string
		target        *time.Duration
	}{{"DEFAULT_TTL", "30m", &c.defaultTTL}, {"MAX_TTL", "168h", &c.maxTTL}, {"CLEANUP_INTERVAL", "30s", &c.cleanupInterval}} {
		value, err := time.ParseDuration(env(setting.key, setting.fallback))
		if err != nil || value <= 0 {
			return c, fmt.Errorf("%s must be a positive duration such as 30m or 24h", setting.key)
		}
		*setting.target = value
	}
	if c.defaultTTL > c.maxTTL {
		return c, errors.New("DEFAULT_TTL cannot exceed MAX_TTL")
	}
	var err error
	c.maxFileSize, err = strconv.ParseInt(env("MAX_FILE_SIZE", "104857600"), 10, 64)
	if err != nil || c.maxFileSize <= 0 || c.maxFileSize > (1<<63-1)-multipartOverhead {
		return c, errors.New("MAX_FILE_SIZE must be a positive byte count below the int64 limit minus 65536")
	}
	if c.publicURL != "" {
		u, err := url.Parse(c.publicURL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
			return c, errors.New("PUBLIC_URL must be an http(s) origin without credentials, path, query, or fragment")
		}
	}
	return c, nil
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func main() {
	c, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}
	if len(os.Args) == 2 && os.Args[1] == "healthcheck" {
		addr := c.addr
		if strings.HasPrefix(addr, ":") {
			addr = "127.0.0.1" + addr
		}
		if strings.HasPrefix(addr, "0.0.0.0:") {
			addr = "127.0.0.1:" + strings.TrimPrefix(addr, "0.0.0.0:")
		}
		client := &http.Client{Timeout: 3 * time.Second}
		res, err := client.Get("http://" + addr + "/healthz")
		if err != nil {
			log.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			log.Fatalf("healthcheck: HTTP %d", res.StatusCode)
		}
		return
	}
	s, err := openStore(c.dataDir)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s.cleanup(time.Now())
	go func() {
		ticker := time.NewTicker(c.cleanupInterval)
		defer ticker.Stop()
		for {
			select {
			case now := <-ticker.C:
				s.cleanup(now)
			case <-ctx.Done():
				return
			}
		}
	}()
	server := &http.Server{
		Addr: c.addr, Handler: newHandler(c, s),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Minute,
		WriteTimeout: 30 * time.Minute, IdleTimeout: 60 * time.Second,
		MaxHeaderBytes: 1 << 20,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			log.Printf("shutdown: %v", err)
		}
	}()
	log.Printf("Tempstore listening on %s; data=%s; default expiry=%s; maximum expiry=%s", c.addr, c.dataDir, c.defaultTTL, c.maxTTL)
	if c.uploadToken == "" {
		log.Print("uploads are public; set UPLOAD_TOKEN before exposing an untrusted endpoint")
	}
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
