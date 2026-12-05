# ---- build ----
FROM golang:1.25 AS builder
WORKDIR /src
COPY go.mod ./
RUN go mod download 2>/dev/null || true
COPY *.go schema.sql ./
RUN go mod tidy && CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /albumstore .

# ---- run ----
FROM alpine:3.20
RUN apk add --no-cache ca-certificates
COPY --from=builder /albumstore /albumstore
RUN mkdir -p /tmp/photos
EXPOSE 8080
CMD ["/albumstore"]
