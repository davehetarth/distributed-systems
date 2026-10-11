# ---- build stage ----
FROM golang:1.25 AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY *.go ./

RUN CGO_ENABLED=0 GOOS=linux go build -o /mapreduce .

# ---- run stage ----
FROM alpine:3.20

# The AWS SDK needs root CA certificates to verify S3's TLS certificate.
# The scratch/alpine base has none by default, so an HTTPS call would fail
# with "x509: certificate signed by unknown authority".
RUN apk add --no-cache ca-certificates

COPY --from=builder /mapreduce /mapreduce

EXPOSE 8080

CMD ["/mapreduce"]
