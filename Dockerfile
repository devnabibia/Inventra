# Build with the Go version declared by go.mod. SQLite remains available for local development; production uses PostgreSQL.
FROM golang:1.26-bookworm AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/inventra .

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S inventra \
    && adduser -S -G inventra inventra
WORKDIR /app
COPY --from=build /out/inventra /usr/local/bin/inventra
RUN mkdir -p /data && chown -R inventra:inventra /data
ENV ADDR=:8080
ENV DB_PATH=/data/inventory.db
# Production deployments should provide DATABASE_URL; SQLite is for local development only.
EXPOSE 8080
USER inventra
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD wget -q -O /dev/null http://127.0.0.1:8080/health || exit 1
ENTRYPOINT ["/usr/local/bin/inventra"]
