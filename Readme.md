# 📬 Telegram Fallback Proxy Bot Service

[🇷🇺 Русский](Readme.md) | [🇬🇧 English](Readme_en.md)

Сервис-прокси для отправки сообщений в Telegram через вашего бота.  
Принимает HTTP-запросы и пересылает сообщения в указанный `chat_id`.

**Для чего это нужно?**  
1. **Стабильность отправки (Fallback):** Проект изначально создавался как "запасной маршрут" для тех случаев, когда основные серверы проекта сталкивались с нестабильностью сети или таймаутами при обращении к `api.telegram.org` (например, из-за сетевых ограничений или особенностей провайдера). Развернув этот легковесный прокси на узле со стабильным доступом к интернету, вы обеспечиваете надежную и гарантированную доставку всех Telegram-уведомлений.
2. **Безопасность токенов:** Это отличный паттерн для скрытия настоящего токена Telegram-бота от клиентских приложений (frontend, mobile apps) или других микросервисов. Вы централизуете логику уведомлений в одном месте и общаетесь с прокси по собственному `ACCESS_TOKEN`.

## 🌟 Особенности (Features)

- 🪶 **Супер-легковесный Docker-образ** (~27 МБ) благодаря multi-stage сборке.
- ⏱️ **Встроенные таймауты HTTP-сервера**, обеспечивающие защиту от DDoS (Slowloris attacks).
- 🛡️ **Защита по памяти** с ограничением размера входящего JSON-запроса (до 1 MB).
- 🔄 **Переиспользование HTTP-клиента** с таймаутами для внешних вызовов к Telegram API, предотвращающее утечки горутин.
- 🛑 **Graceful shutdown**: при получении `SIGTERM`/`SIGINT` сервер дожидается завершения активных запросов перед остановкой.
- ❤️ **Защищённый healthcheck** с обязательной авторизацией по `X-Access-Token`.
- ⚙️ **Гибкая конфигурация**: порт, эндпоинты и доступы легко настраиваются через переменные окружения.

---

## ⚙️ Переменные окружения

Сервис может читать настройки из `.env` или из системных переменных окружения. Минимально обязательны только `TELEGRAM_TOKEN` и `ACCESS_TOKEN`.

Скопируйте шаблон и впишите свои токены — `.env` в git не попадает:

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

- `TELEGRAM_TOKEN` — токен Telegram-бота.
- `ACCESS_TOKEN` — токен для доступа к API (передаётся в заголовке запроса).
- `PORT` — порт HTTP-сервера внутри контейнера/процесса, по умолчанию `8080`.
- `PROXY_ENDPOINT` — эндпоинт (URI путь), по умолчанию используется `/service/proxy/telegram`.
- `HEALTHCHECK_ENDPOINT` — эндпоинт проверки состояния, по умолчанию `/healthz`.
- `SHUTDOWN_TIMEOUT` — максимальное время ожидания завершения активных запросов при остановке сервера (в секундах), по умолчанию `15`.

---

## 🚀 Запуск

### 1. Сборка Docker-образа

```bash
docker build -t telegram-proxy .
```

### 2. Запуск контейнера

```bash
docker run -d \
  --name telegram-proxy \
  --restart unless-stopped \
  -p 8080:8080 \
  --env-file .env \
  telegram-proxy
```

`--restart unless-stopped` автоматически поднимет контейнер после падения или перезапуска Docker daemon.

Если меняете `PORT`, пробрасывайте тот же порт и снаружи:

```bash
docker run -d \
  --name telegram-proxy \
  --restart unless-stopped \
  -p 9090:9090 \
  --env-file .env \
  -e PORT=9090 \
  telegram-proxy
```

### 3. Несколько ботов

Один экземпляр обслуживает одного бота. Для каждого следующего бота запустите ещё один контейнер из того же образа: со своим env-файлом, своим именем и своим внешним портом. Внутри контейнера порт можно оставить `8080`.

```bash
cp .env.example .env.bot2   # впишите TELEGRAM_TOKEN и ACCESS_TOKEN второго бота
```

```bash
docker run -d \
  --name telegram-proxy-bot2 \
  --restart unless-stopped \
  -p 8081:8080 \
  --env-file .env.bot2 \
  telegram-proxy
```

Каждый экземпляр полностью независим: у него свой `ACCESS_TOKEN`, свой healthcheck на своём порту, и клиент одного бота не может отправить сообщение от имени другого. Файлы `.env.*` не попадают ни в git, ни в Docker-образ.

---

## 🔗 Использование

### Отправка сообщения

```bash
curl -X POST http://localhost:8080/service/proxy/telegram \
  -H "Content-Type: application/json" \
  -H "X-Access-Token: your_api_access_token" \
  -d '{"chat_id": "123456789", "message": "Сообщение"}'
```

### Параметры запроса

| Поле       | Тип     | Описание                                                         |
|------------|---------|------------------------------------------------------------------|
| chat_id    | string  | ID чата или пользователя                                         |
| message    | string  | Текст сообщения                                                  |
| parse_mode | string  | Необязательно: `HTML`, `MarkdownV2` или `Markdown`. Без него — обычный текст |

Telegram принимает не больше 4096 символов. Более длинный обычный текст прокси обрезает до лимита и ставит в конце `…`, чтобы сообщение дошло. Текст с `parse_mode` не обрезается (обрезка может сломать разметку): если он длиннее лимита, вернётся `400` от Telegram.

```bash
curl -X POST http://localhost:8080/service/proxy/telegram \
  -H "Content-Type: application/json" \
  -H "X-Access-Token: your_api_access_token" \
  -d '{"chat_id": "123456789", "message": "<b>Сервер упал</b>", "parse_mode": "HTML"}'
```

---

## ❤️ Healthcheck

Healthcheck подтверждает, что сервис запущен, и дополнительно проверяет доступность Telegram Bot API, вызывая метод `getMe` (он же валидирует токен бота). Доступ к нему всегда защищён тем же `X-Access-Token`.

```bash
curl -X GET http://localhost:8080/healthz \
  -H "X-Access-Token: your_api_access_token"
```

Если сервис и Telegram API доступны — ответ `200 OK`:

```json
{"status":"ok","telegram":"ok"}
```

Если Telegram API недоступен или токен неверный — ответ `503 Service Unavailable`:

```json
{"status":"degraded","telegram":"unavailable"}
```

Проверка Telegram ограничена таймаутом 5 секунд, чтобы healthcheck не зависал. Если вы переопределили `PORT` или `HEALTHCHECK_ENDPOINT`, используйте их значения в URL.

---

## ✅ Ответы API

### Прокси-эндпоинт

- `204 No Content` — сообщение успешно отправлено.
- `400 Bad Request` — отсутствует `chat_id` или `message`, либо передан невалидный JSON.
- `401 Unauthorized` — неверный или отсутствующий `X-Access-Token`.
- `405 Method Not Allowed` — используется не `POST`.
- `400 Bad Request` / `403 Forbidden` — Telegram отклонил сообщение (например, `chat not found`, слишком длинный текст, бот заблокирован пользователем). В теле — описание ошибки от Telegram; повторять запрос бессмысленно.
- `429 Too Many Requests` — превышен лимит Telegram. Заголовок `Retry-After` говорит, через сколько секунд повторить.
- `500 Internal Server Error` — Telegram недоступен, не ответил вовремя или токен бота неверный.

### Healthcheck

- `200 OK` — сервис доступен и токен валиден.
- `401 Unauthorized` — неверный или отсутствующий `X-Access-Token`.
- `405 Method Not Allowed` — используется не `GET`.
- `503 Service Unavailable` — Telegram API недоступен или токен бота неверный.

---

## 📦 Пример `.env`

```env
TELEGRAM_TOKEN=123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11
ACCESS_TOKEN=my-secret-token
PORT=8080
PROXY_ENDPOINT=/my/custom/endpoint
HEALTHCHECK_ENDPOINT=/internal/healthz
SHUTDOWN_TIMEOUT=15
```

---

## 🛡️ Безопасность

- Все рабочие эндпоинты, включая `healthcheck`, требуют корректный заголовок `X-Access-Token`.
- Токен бота никогда не пишется в логи и не отдаётся клиенту.
- При необходимости можно дополнительно ограничить доступ к API по IP.

---

## 🧪 Тесты

```bash
go test ./...
```
