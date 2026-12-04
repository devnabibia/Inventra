# Build with the Go version declared by go.mod. modernc.org/sqlite is pure Go.
FROM golang:1.26-bookworm AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/touchin .

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S touchin \
    && adduser -S -G touchin touchin
WORKDIR /app
COPY --from=build /out/touchin /usr/local/bin/touchin
RUN mkdir -p /data && chown -R touchin:touchin /data
ENV ADDR=:8080
ENV DB_PATH=/data/inventory.db
VOLUME ["/data"]
EXPOSE 8080
USER touchin
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD wget -q -O /dev/null http://127.0.0.1:8080/health || exit 1
ENTRYPOINT ["/usr/local/bin/touchin"]
