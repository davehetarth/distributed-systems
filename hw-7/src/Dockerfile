# ---- build stage ----
FROM golang:1.25 AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
# CGO_ENABLED=0 produces a static binary that runs on Alpine (musl, not glibc).
RUN CGO_ENABLED=0 GOOS=linux go build -o /order-service .

# ---- run stage ----
FROM alpine:3.20
# The AWS SDK talks to SNS over HTTPS and Alpine ships no root certificates.
RUN apk add --no-cache ca-certificates
COPY --from=builder /order-service /order-service
EXPOSE 8080
CMD ["/order-service"]
