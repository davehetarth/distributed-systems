# ---- build stage ----
FROM golang:1.25 AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 GOOS=linux go build -o /order-processor .

# ---- run stage ----
FROM alpine:3.20
# The AWS SDK calls SQS over HTTPS; Alpine ships no root certificates.
RUN apk add --no-cache ca-certificates
COPY --from=builder /order-processor /order-processor
# No EXPOSE: the processor serves no traffic, it only polls SQS.
CMD ["/order-processor"]
