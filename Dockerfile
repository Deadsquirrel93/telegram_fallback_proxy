FROM golang:1.27.4-alpine3.24 AS builder

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o telegram-proxy .

FROM alpine:3.24.4

RUN apk --no-cache add ca-certificates

WORKDIR /root/

RUN addgroup -S appgroup && adduser -S appuser -G appgroup
USER appuser

COPY --from=builder /app/telegram-proxy .

EXPOSE 8080

CMD ["./telegram-proxy"]
