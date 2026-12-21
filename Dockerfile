FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/tempstore .

FROM alpine:3.23
RUN apk add --no-cache ca-certificates \
    && addgroup -S -g 10001 tempstore \
    && adduser -S -D -H -u 10001 -G tempstore tempstore \
    && mkdir -p /app /data \
    && chown 10001:10001 /data
COPY --from=build /out/tempstore /app/tempstore
ENV ADDR=:8080 DATA_DIR=/data
USER 10001:10001
WORKDIR /app
EXPOSE 8080
VOLUME ["/data"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 CMD ["/app/tempstore", "healthcheck"]
ENTRYPOINT ["/app/tempstore"]
