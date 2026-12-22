FROM golang:1.23-alpine AS builder

WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o image-downloader .

FROM gcr.io/go-containerregistry/crane:latest AS crane-bin

FROM alpine:3.20

RUN apk add --no-cache ca-certificates tzdata
ENV TZ=Asia/Shanghai

WORKDIR /app
COPY --from=crane-bin /ko-app/crane /usr/local/bin/crane
COPY --from=builder /app/image-downloader /app/image-downloader

EXPOSE 8989
VOLUME ["/app/data"]
ENV DB_PATH=/app/data/fetcher.db

CMD ["/app/image-downloader"]
