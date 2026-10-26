# ---- build stage ----
FROM golang:1.25 AS builder

WORKDIR /src

# Copied before the source so that editing code does not invalidate the
# cached dependency download.
COPY go.mod go.sum ./
RUN go mod download

COPY *.go ./

# CGO_ENABLED=0 produces a fully static binary. Without it, Go links against
# glibc and the binary fails on Alpine, which uses musl.
RUN CGO_ENABLED=0 GOOS=linux go build -o /product-service .

# ---- run stage ----
FROM alpine:3.20

COPY --from=builder /product-service /product-service

EXPOSE 8080

CMD ["/product-service"]
