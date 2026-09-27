# ---- build stage ----
FROM golang:1.27 AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY *.go ./

RUN CGO_ENABLED=0 GOOS=linux go build -o /albums .

# ---- run stage ----
FROM alpine:3.20

COPY --from=builder /albums /albums

EXPOSE 8080

CMD ["/albums"]
