# ---- build stage ----
FROM golang:1.25 AS builder
WORKDIR /src
COPY go.mod ./
COPY *.go ./
RUN CGO_ENABLED=0 GOOS=linux go build -o /kvstore .

# ---- run stage ----
FROM alpine:3.20
RUN apk add --no-cache ca-certificates curl
COPY --from=builder /kvstore /kvstore
EXPOSE 8080
CMD ["/kvstore"]
