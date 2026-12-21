# Temporary object storage

A self-hosted temporary file-sharing service with a browser upload interface, selectable expiration, and shareable download URLs. Any file type can be stored. The Go backend uses only the standard library; the browser needs no external assets or services.

## Contents

- [Requirements](#requirements)
- [Quick start with Docker Compose](#quick-start-with-docker-compose)
- [Run locally without Docker](#run-locally-without-docker)
- [Upload and download API](#upload-and-download-api)
- [Configuration](#configuration)
- [Public deployments](#public-deployments)
- [Development](#development)

## Requirements

- **Docker** with the Compose plugin (recommended), **or**
- **Go 1.23+** to build and run the binary directly.

No database or external service is needed; files and metadata live on the local filesystem.

## Quick start with Docker Compose

Clone the repository and start the service:

```sh
git clone https://github.com/LeanFoundry/tempstore.git
cd tempstore
cp .env.example .env
# Optionally edit .env before starting.
docker compose up --build -d
```

Open <http://localhost:8080> (or the configured `HOST_PORT`). Select files and their lifetime, upload, then copy the resulting links. Multiple files are uploaded as separate sequential requests. When upload authentication is enabled, enter the token in the browser; it is held only in memory, not browser storage.

Select **Docs & API** in the page header (or open `/#docs`) for browser instructions, expiration and automatic deletion behavior, a curl example using the current site’s origin, authentication guidance, error codes, and privacy limits. Documentation displays the server’s live size and lifetime limits.

Pasting, dropping, or selecting a supported raster image displays a local thumbnail before upload. PNG, JPEG, GIF, WebP, AVIF, BMP, and ICO previews use browser-local object URLs; removing or clearing files and completing an upload releases those URLs. Corrupt images show “Preview unavailable” without blocking upload. SVG and other files remain uploadable without a preview. Shared download links still return attachments, not inline previews.

If port 8080 is already occupied, set `HOST_PORT=18081` (or another free port) in `.env` before starting. The application always listens on port 8080 inside the container.

The container runs as UID/GID `10001:10001` with a read-only root filesystem, dropped Linux capabilities, and no privilege escalation. `/data` is writable and persisted in the `tempstore-data` named volume; a small `/tmp` tmpfs is also available. The image includes CA certificates and a statically built Go executable. Health checks use the executable's `healthcheck` subcommand, not curl or wget.

```sh
docker compose logs -f tempstore
docker compose stop             # Stop; preserve files and the volume.
docker compose start            # Restart stopped containers.
docker compose down             # Remove containers/network; preserve named volume.
```

**Destructive:** `docker compose down -v` also removes the volume and all stored files. Never use it when you intend to retain uploads. Changing the Compose project name can select a different named volume.

### Docker without Compose

```sh
docker build -t tempstore .
docker run -d --name tempstore -p 8080:8080 \
  -v tempstore-data:/data \
  -e DEFAULT_TTL=30m -e MAX_TTL=168h \
  --read-only --cap-drop=ALL --security-opt=no-new-privileges \
  --restart unless-stopped tempstore
```

Use `-e PUBLIC_URL=https://files.example.com` and `-e UPLOAD_TOKEN=your-long-random-secret` when needed. Named volumes are initialized with the image’s `/data` ownership; if you substitute a host bind mount, ensure UID/GID `10001:10001` can write it.


## Upload and download API

Upload exactly one file and optionally a lifetime using multipart form data. The fields may appear in either order:

```sh
curl --fail-with-body \
  -F 'file=@./example.pdf' \
  -F 'expires_in=24h' \
  http://localhost:8080/api/files
```

The `file` part is required. Omit `expires_in` for the default lifetime; otherwise supply a positive Go duration no longer than `MAX_TTL`. Examples: `60s`, `30m`, `24h`, `168h`. Go durations do not support a `d` unit, so use `24h` rather than `1d`.

A successful upload returns HTTP **201** with JSON fields:

```json
{
  "id": "opaque-file-id",
  "filename": "example.pdf",
  "size": 12345,
  "expires_at": "2026-11-07T12:00:00Z",
  "url": "/f/opaque-file-id/example.pdf"
}
```

`size` is the stored byte count, `expires_at` is an RFC3339 timestamp, and `url` is the download path. With `PUBLIC_URL` configured, `url` is absolute instead. Use the returned URL rather than constructing filenames or identifiers yourself. For relative URLs, prepend the service origin when sharing outside the browser.

```sh
curl --fail -OJ 'http://localhost:8080/f/opaque-file-id/example.pdf'
curl --head 'http://localhost:8080/f/opaque-file-id/example.pdf'
```

`GET` downloads use `Content-Disposition: attachment`; `HEAD` returns download headers without a body. Missing or expired objects return **404**, even if their bytes have not yet been removed from disk. Expiration is checked on each read, not merely during cleanup. A periodic cleanup pass reclaims expired bytes; the cleanup interval is not an extension of link lifetime. Clients must allow time for disk reclamation after expiry.

The lifetime starts after the upload completes. A download already in progress when expiry passes may finish; expiry blocks new requests, not bytes already being transferred. There is no S3-compatible API; this is an HTTP file-sharing service.

Application errors use JSON `{ "error": "description" }`; routing-level method errors may use plain text. Expected statuses include **400** for malformed multipart requests or invalid lifetime, **401** for a missing/incorrect required upload token, **404** for an unavailable download, **405** for an unsupported method, **413** for an oversized upload, and **500** for an internal/storage failure. Successful downloads and API reads return **200**; byte-range downloads return **206**.

Additional endpoints:

- `GET /api/config`: JSON `default_ttl_seconds`, `max_ttl_seconds`, `max_file_size`, and `authentication_required` for clients.
- `GET /healthz`: JSON `{ "status": "ok" }` for liveness.

There is no listing or deletion API. Share links remain public until expiry.

### Optional upload authentication

Set `UPLOAD_TOKEN` to a long random secret and restart/recreate the service. Authentication protects only uploads, not downloads, configuration, or health checks.

```sh
curl --fail-with-body \
  -H "Authorization: Bearer $UPLOAD_TOKEN" \
  -F 'file=@./example.pdf' \
  -F 'expires_in=30m' \
  http://localhost:8080/api/files
```

This shell example requires `UPLOAD_TOKEN` to be exported in your shell; Compose reading `.env` does not export it. Do not put the token into a shared download URL. Protect `.env` and avoid committing secrets.

## Configuration

For Compose, copy `.env.example` to `.env` and edit it; run `docker compose up -d --build` after changes. Compose injects the configured values into the container. For local execution, export environment variables yourself; the application does not load `.env` automatically.

| Variable | Default | Meaning |
| --- | --- | --- |
| `HOST_PORT` | `8080` | Compose-only published host port; container listens on 8080. |
| `ADDR` | `:8080` | Go HTTP listen address; Compose fixes this to `:8080`. |
| `DATA_DIR` | `./data` | Local storage directory; Compose fixes this to `/data`. |
| `DEFAULT_TTL` | `30m` | Lifetime when an upload omits `expires_in`. |
| `MAX_TTL` | `168h` | Maximum permitted upload lifetime; must accommodate the default. |
| `MAX_FILE_SIZE` | `104857600` | Maximum bytes per file (100 MiB). |
| `CLEANUP_INTERVAL` | `30s` | Interval between expired-file cleanup passes. |
| `PUBLIC_URL` | empty | External HTTP(S) origin used to generate absolute share URLs; no path, credentials, query, or fragment. Empty produces relative URLs. |
| `UPLOAD_TOKEN` | empty | Optional upload-only bearer token; empty allows anonymous uploads. |

Duration settings use positive Go duration strings. Choose a writable data directory and sufficient disk space. Persist the complete data directory, including metadata, across restarts. Use **one process/replica per volume**; do not share a data directory between running instances. Container restarts retain uploads in the named volume, but do not extend their original expiration.

## Public deployments

Place the service behind an external reverse proxy providing HTTPS. Set `PUBLIC_URL` to the externally reachable HTTP(S) origin, for example `https://files.example.com`, so generated links have the correct scheme and host. Request `Host` and forwarded headers are not trusted to determine the public link origin. Do not rely on `X-Forwarded-Host` or `X-Forwarded-Proto` to configure it. Serve the application at the origin root; subpath hosting is not supported.

Configure proxy upload/body size limits to allow `MAX_FILE_SIZE` plus multipart overhead, and appropriate upload/download timeouts. If the proxy has a smaller limit it may reject requests before the application's JSON error handling. Restrict direct access to the backend as appropriate; Compose's default port publication binds on all host interfaces. For a local reverse proxy, consider changing the port mapping to `127.0.0.1:${HOST_PORT:-8080}:8080`.

There is **no total-storage quota or built-in rate limiting**. A per-file size limit and expiration are not safeguards against disk exhaustion or abuse. Protect public deployments externally with access controls, rate limits, monitoring, and storage capacity limits. Avoid putting confidential content into this service without accepting that anyone who obtains a link can download it until expiry. Upload authentication does not make shared links private, and expiry cannot revoke copies already downloaded. File deletion is ordinary filesystem cleanup, not guaranteed secure erasure.

### Behind Traefik (optional)

`compose.yaml` carries Traefik labels that route a host name to container port **8080** using router/service name `tempstore`. They do nothing unless a Traefik instance watches this Docker host. Configure them in `.env`:

```sh
TRAEFIK_HOST=files.example.com     # Host() rule for the router
TRAEFIK_ENTRYPOINT=web             # Traefik entrypoint name
PUBLIC_URL=https://files.example.com
```

Then apply and verify:

```sh
docker compose config --quiet
docker compose up -d --build --wait tempstore
curl --fail https://files.example.com/healthz
```

Notes:

- Router and service names must be unique across all containers Traefik sees; if another service already uses `tempstore`, rename them in `compose.yaml`, or Traefik reports "Router defined multiple times" and returns 404.
- The service label must point at container port **8080**, not the published `HOST_PORT`.
- If Traefik runs with host networking it can reach the container's bridge IP directly. If Traefik uses bridge networking, attach it and this service to the same external Docker network and add a `traefik.docker.network=<network>` label.
- Terminate HTTPS at Traefik or in front of it, and set `CLEANUP_INTERVAL` lower (for example `1s`) if you want expired files reclaimed almost immediately.

## Run locally without Docker

Install Go 1.23 or later, then from the repository root:

```sh
go run .
```

Open <http://localhost:8080>. Defaults store uploads in `./data`. To override settings:

```sh
DATA_DIR=./data DEFAULT_TTL=1h MAX_TTL=168h PUBLIC_URL=http://localhost:8080 go run .
```

Build and run a standalone executable if desired:

```sh
go build -o tempstore .
./tempstore
# In another terminal:
./tempstore healthcheck
```

The healthcheck subcommand probes `/healthz` at the configured `ADDR` (default loopback port 8080) and exits unsuccessfully when the service is unavailable. Stop the local service with Ctrl-C; retained files remain subject to their original expiration on subsequent reads and cleanup.

## Development

```sh
go vet ./...
go test ./...                       # unit and HTTP handler tests
go test -coverprofile=coverage.out ./...
```

Project layout:

| Path | Purpose |
| --- | --- |
| `main.go` | Configuration loading, background cleanup, HTTP server, `healthcheck` subcommand. |
| `http.go` | Routes: upload, download, `/api/config`, `/healthz`, embedded web UI. |
| `store.go` | Filesystem object store: staging, atomic commit, metadata, expiry cleanup. |
| `http_test.go` | Handler tests. |
| `web/` | Browser UI (HTML, CSS, JS) with no external assets. |
| `Dockerfile`, `compose.yaml` | Hardened container image and Compose deployment. |

Never commit `.env`; it is ignored by `.gitignore` and `.dockerignore`. Use `.env.example` as the template.
