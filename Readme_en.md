# 📬 Telegram Fallback Proxy Bot Service

[🇷🇺 Русский](Readme.md) | [🇬🇧 English](Readme_en.md)

A proxy service for sending messages to Telegram via your bot.  
Receives HTTP requests and forwards texts to the specified `chat_id`.

**Why use this proxy?**  
1. **Reliable Message Delivery (Fallback):** This project was originally designed as a "safeguard route" for instances when main application servers encountered network instability or constant timeouts while trying to reach `api.telegram.org` (e.g., due to regional network restrictions or ISP routing issues). By deploying this lightweight proxy on a node with a stable internet connection, you can guarantee the reliable delivery of all your Telegram notifications.
2. **Token Security:** It serves as an excellent architectural pattern for hiding your actual Telegram bot token from client applications (frontend, mobile apps) or internal microservices. You centralize the notification logic and interact with the proxy using a specific internal `ACCESS_TOKEN`.

## 🌟 Features

- 🪶 **Super-lightweight Docker image** (~27 MB) thanks to multi-stage builds.
- ⏱️ **Built-in HTTP server timeouts**, protecting against DDoS (Slowloris attacks).
- 🛡️ **Memory protection** with proper limits on incoming JSON payload sizes (up to 1 MB).
- 🔄 **Re-utilised HTTP client** with timeouts for outgoing Telegram API calls, preventing goroutine leaks.
- 🛑 **Graceful shutdown**: on `SIGTERM`/`SIGINT` the server waits for in-flight requests to finish before stopping.
- ❤️ **Protected healthcheck** that always requires `X-Access-Token`.
- ⚙️ **Flexible configuration**: port, endpoints, and access tokens are easily configurable via environment variables.

---

## ⚙️ Environment Variables

The service can load configuration from `.env` or from system environment variables. Only `TELEGRAM_TOKEN` and `ACCESS_TOKEN` are strictly required.

Copy the template and fill in your tokens — `.env` is git-ignored:

```bash
cp .env.example .env
```

```env
TELEGRAM_TOKEN=your_telegram_bot_token
ACCESS_TOKEN=your_api_access_token
PORT=8080
PROXY_ENDPOINT=/service/proxy/telegram
HEALTHCHECK_ENDPOINT=/healthz
SHUTDOWN_TIMEOUT=15
```

- `TELEGRAM_TOKEN` — your Telegram bot token (from BotFather).
- `ACCESS_TOKEN` — an API access token acting as a secret password (passed in request headers).
- `PORT` — the HTTP server port inside the container/process, defaults to `8080`.
- `PROXY_ENDPOINT` — custom routing URI, defaults to `/service/proxy/telegram`.
- `HEALTHCHECK_ENDPOINT` — healthcheck URI, defaults to `/healthz`.
- `SHUTDOWN_TIMEOUT` — maximum time in seconds to wait for in-flight requests to finish on shutdown, defaults to `15`.

---

## 🚀 Deployment

### 1. Build Docker image

```bash
docker build -t telegram-proxy .
```

### 2. Run the container

```bash
docker run -d \
  --name telegram-proxy \
  --restart unless-stopped \
  -p 8080:8080 \
  --env-file .env \
  telegram-proxy
```

`--restart unless-stopped` makes Docker restart the container automatically after a crash or after the Docker daemon restarts.

If you change `PORT`, expose the same port on both sides:

```bash
docker run -d \
  --name telegram-proxy \
  --restart unless-stopped \
  -p 9090:9090 \
  --env-file .env \
  -e PORT=9090 \
  telegram-proxy
```

### 3. Multiple bots

One instance serves one bot. For every additional bot, run another container from the same image with its own env file, its own name and its own host port. The port inside the container can stay `8080`.

```bash
cp .env.example .env.bot2   # fill in the second bot's TELEGRAM_TOKEN and ACCESS_TOKEN
```

```bash
docker run -d \
  --name telegram-proxy-bot2 \
  --restart unless-stopped \
  -p 8081:8080 \
  --env-file .env.bot2 \
  telegram-proxy
```

Every instance is fully independent: it has its own `ACCESS_TOKEN` and its own healthcheck on its own port, and a client of one bot cannot send messages as another. `.env.*` files are kept out of both git and the Docker image.

---

## 🔗 Usage

### Send a message

```bash
curl -X POST http://localhost:8080/service/proxy/telegram \
  -H "Content-Type: application/json" \
  -H "X-Access-Token: your_api_access_token" \
  -d '{"chat_id": "123456789", "message": "Message body"}'
```

### Request Payload

| Field      | Type    | Description                                                        |
|------------|---------|--------------------------------------------------------------------|
| chat_id    | string  | Destination Chat / User ID                                         |
| message    | string  | The text content to send                                           |
| parse_mode | string  | Optional: `HTML`, `MarkdownV2` or `Markdown`. Omit it for plain text |

Telegram accepts at most 4096 characters. Longer plain text is cut to the limit and ends with `…`, so the message still arrives. Text with `parse_mode` is never cut (cutting could break the markup): if it is over the limit, Telegram's `400` is returned.

```bash
curl -X POST http://localhost:8080/service/proxy/telegram \
  -H "Content-Type: application/json" \
  -H "X-Access-Token: your_api_access_token" \
  -d '{"chat_id": "123456789", "message": "<b>Server is down</b>", "parse_mode": "HTML"}'
```

---

## ❤️ Healthcheck

The healthcheck confirms that the service is running and additionally verifies that the Telegram Bot API is reachable by calling the `getMe` method (which also validates the bot token). Access is always protected by the same `X-Access-Token`.

```bash
curl -X GET http://localhost:8080/healthz \
  -H "X-Access-Token: your_api_access_token"
```

When both the service and the Telegram API are available, it returns `200 OK`:

```json
{"status":"ok","telegram":"ok"}
```

When the Telegram API is unreachable or the token is invalid, it returns `503 Service Unavailable`:

```json
{"status":"degraded","telegram":"unavailable"}
```

The Telegram check is bounded by a 5-second timeout so the healthcheck never hangs. If you override `PORT` or `HEALTHCHECK_ENDPOINT`, use those values in the URL.

---

## ✅ API Responses

### Proxy endpoint

- `204 No Content` — message was sent successfully.
- `400 Bad Request` — missing `chat_id` or `message`, or invalid JSON body.
- `401 Unauthorized` — missing or invalid `X-Access-Token`.
- `405 Method Not Allowed` — method is not `POST`.
- `400 Bad Request` / `403 Forbidden` — Telegram rejected the message (e.g. `chat not found`, text too long, bot blocked by the user). The body holds Telegram's description; retrying will not help.
- `429 Too Many Requests` — Telegram rate limit hit. The `Retry-After` header says how many seconds to wait.
- `500 Internal Server Error` — Telegram is unreachable, timed out, or the bot token is invalid.

### Healthcheck

- `200 OK` — service is reachable and the token is valid.
- `401 Unauthorized` — missing or invalid `X-Access-Token`.
- `405 Method Not Allowed` — method is not `GET`.
- `503 Service Unavailable` — Telegram API is unreachable or the bot token is invalid.

---

## 📦 `.env` Example

```env
TELEGRAM_TOKEN=123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11
ACCESS_TOKEN=my-secret-token
PORT=8080
PROXY_ENDPOINT=/my/custom/endpoint
HEALTHCHECK_ENDPOINT=/internal/healthz
SHUTDOWN_TIMEOUT=15
```

---

## 🛡️ Security Advice

- All working endpoints, including `healthcheck`, require a valid `X-Access-Token`.
- The bot token is never written to logs or returned to clients.
- If you expose the service to a public subnet, consider adding IP whitelisting as an extra layer.

---

## 🧪 Tests

```bash
go test ./...
```
