# ---- build stage ----
FROM golang:1.25 AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
# schema.sql is embedded into the binary with //go:embed, so it must be
# present at compile time — the running image needs no copy of it.
COPY schema.sql ./
RUN CGO_ENABLED=0 GOOS=linux go build -o /cart-service .

# ---- run stage ----
FROM alpine:3.20
RUN apk add --no-cache ca-certificates
COPY --from=builder /cart-service /cart-service
EXPOSE 8080
CMD ["/cart-service"]
