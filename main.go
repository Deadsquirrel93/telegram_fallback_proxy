// Package main implements a simple HTTP proxy service that forwards
// incoming JSON requests as text messages to a Telegram bot.
package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"

	"github.com/joho/godotenv"
)

// TelegramRequest represents the expected JSON payload from the client.
type TelegramRequest struct {
	ChatID    string `json:"chat_id"`
	Message   string `json:"message"`
	ParseMode string `json:"parse_mode"` // optional: HTML, MarkdownV2 or Markdown; empty means plain text
}

// telegramPayload represents the outgoing JSON structure required by Telegram API.
type telegramPayload struct {
	ChatID    string `json:"chat_id"`
	Text      string `json:"text"`
	ParseMode string `json:"parse_mode,omitempty"`
}

var (
	// defaultClient is reused across requests. Its timeout is below the server's
	// WriteTimeout (10s), so a slow Telegram still gets the caller a proper error
	// instead of a dropped connection.
	defaultClient = &http.Client{
		Timeout: 8 * time.Second,
	}

	// telegramAPI is a variable so tests can point it at a fake server.
	telegramAPI = "https://api.telegram.org"
)

const (
	defaultProxyEndpoint          = "/service/proxy/telegram"
	defaultHealthcheckEndpoint    = "/healthz"
	defaultPort                   = "8080"
	defaultShutdownTimeoutSeconds = 15
)

func normalizeListenAddr(port string) string {
	port = strings.TrimSpace(port)
	if port == "" {
		port = defaultPort
	}
	if !strings.HasPrefix(port, ":") {
		port = ":" + port
	}

	return port
}

func authorizeRequest(r *http.Request, accessToken string) bool {
	return subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Access-Token")), []byte(accessToken)) == 1
}

// telegramError is a non-200 answer from the Bot API.
type telegramError struct {
	Status      int    `json:"-"`
	Description string `json:"description"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

func (e *telegramError) Error() string {
	return fmt.Sprintf("telegram API error (status %d): %s", e.Status, e.Description)
}

// withoutURL drops the request URL from net/http errors: it contains the bot token.
func withoutURL(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}

// callTelegram calls a Bot API method: POST with a JSON payload, or GET when
// payload is nil. A non-200 answer is returned as *telegramError.
func callTelegram(ctx context.Context, token, method string, payload any) error {
	httpMethod, body := http.MethodGet, io.Reader(nil)
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("failed to marshal payload: %w", err)
		}
		httpMethod, body = http.MethodPost, bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, httpMethod, fmt.Sprintf("%s/bot%s/%s", telegramAPI, token, method), body)
	if err != nil {
		return fmt.Errorf("failed to create http request: %w", withoutURL(err))
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := defaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("http request failed: %w", withoutURL(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		return nil
	}

	// Read a limited amount of data to avoid resource exhaustion in case of unexpectedly large error answers
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 10*1024))
	tgErr := &telegramError{Status: resp.StatusCode}
	if json.Unmarshal(raw, tgErr) != nil || tgErr.Description == "" {
		tgErr.Description = string(raw)
	}
	return tgErr
}

// telegramMaxText is the sendMessage text limit. Counted in UTF-16 code units:
// Telegram measures text that way, and it is never fewer than characters.
const telegramMaxText = 4096

// truncateText cuts text longer than telegramMaxText and ends it with "…",
// so a long alert arrives shortened instead of being rejected by Telegram.
func truncateText(s string) string {
	units, cut := 0, -1
	for i, r := range s {
		units += utf16.RuneLen(r)
		if cut < 0 && units > telegramMaxText-1 {
			cut = i // the prefix before this rune leaves room for "…"
		}
		if units > telegramMaxText {
			return s[:cut] + "…"
		}
	}
	return s
}

// newMux wires the proxy and healthcheck handlers.
func newMux(botToken, accessToken, proxyEndpoint, healthcheckEndpoint string) *http.ServeMux {
	proxyHandler := func(w http.ResponseWriter, r *http.Request) {
		if !authorizeRequest(r, accessToken) {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		// Prevent huge payloads via LimitReader (e.g. 1 MB limit)
		// This protects the service from reading indefinitely large requests.
		limitReader := io.LimitReader(r.Body, 1024*1024)
		var req TelegramRequest
		if err := json.NewDecoder(limitReader).Decode(&req); err != nil {
			http.Error(w, "Invalid request body", http.StatusBadRequest)
			return
		}

		if req.ChatID == "" || req.Message == "" {
			http.Error(w, "Missing chat_id or message fields", http.StatusBadRequest)
			return
		}

		payload := telegramPayload{ChatID: req.ChatID, Text: req.Message, ParseMode: req.ParseMode}
		// ponytail: formatted text is not cut, as that could break its markup;
		// over 4096 it gets Telegram's 400. Strip tags before cutting if that becomes a problem.
		if payload.ParseMode == "" {
			payload.Text = truncateText(payload.Text)
		}
		if err := callTelegram(r.Context(), botToken, "sendMessage", payload); err != nil {
			log.Printf("Failed to send message to [%s]: %v", req.ChatID, err)

			// Errors the caller can act on are passed through; anything else
			// (bad bot token, Telegram outage, network) is our problem: 500.
			var tgErr *telegramError
			if errors.As(err, &tgErr) {
				switch tgErr.Status {
				case http.StatusTooManyRequests:
					if tgErr.Parameters.RetryAfter > 0 {
						w.Header().Set("Retry-After", strconv.Itoa(tgErr.Parameters.RetryAfter))
					}
					fallthrough
				case http.StatusBadRequest, http.StatusForbidden:
					http.Error(w, tgErr.Description, tgErr.Status)
					return
				}
			}
			http.Error(w, "Failed to send message via Telegram", http.StatusInternalServerError)
			return
		}

		w.WriteHeader(http.StatusNoContent)
	}

	healthcheckHandler := func(w http.ResponseWriter, r *http.Request) {
		if !authorizeRequest(r, accessToken) {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		// Verify Telegram API reachability with a bounded timeout so the
		// healthcheck never hangs longer than the server's WriteTimeout.
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()

		resp := map[string]string{
			"status":   "ok",
			"telegram": "ok",
		}
		statusCode := http.StatusOK

		if err := callTelegram(ctx, botToken, "getMe", nil); err != nil {
			log.Printf("Healthcheck: Telegram API unavailable: %v", err)
			resp["status"] = "degraded"
			resp["telegram"] = "unavailable"
			// Signal unhealthy state to orchestrators / monitors via status code.
			statusCode = http.StatusServiceUnavailable
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(statusCode)
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			log.Printf("Failed to write healthcheck response: %v", err)
		}
	}

	// Method patterns make ServeMux answer 405 with an Allow header on its own.
	mux := http.NewServeMux()
	mux.HandleFunc(http.MethodPost+" "+proxyEndpoint, proxyHandler)
	mux.HandleFunc(http.MethodGet+" "+healthcheckEndpoint, healthcheckHandler)
	return mux
}

func main() {
	// We ignore the error from godotenv.Load().
	// This is critical for Docker / CI environments where .env files do not exist,
	// and environment variables are passed directly to the container.
	if err := godotenv.Load(); err != nil {
		log.Println("Note: .env file not found, continuing with system environment variables.")
	}

	botToken := os.Getenv("TELEGRAM_TOKEN")
	accessToken := os.Getenv("ACCESS_TOKEN")
	proxyEndpoint := os.Getenv("PROXY_ENDPOINT")
	healthcheckEndpoint := os.Getenv("HEALTHCHECK_ENDPOINT")
	listenAddr := normalizeListenAddr(os.Getenv("PORT"))

	if botToken == "" || accessToken == "" {
		log.Fatal("Error: TELEGRAM_TOKEN and ACCESS_TOKEN must be provided.")
	}
	if proxyEndpoint == "" {
		proxyEndpoint = defaultProxyEndpoint
	}
	if healthcheckEndpoint == "" {
		healthcheckEndpoint = defaultHealthcheckEndpoint
	}

	// Use custom http.Server instead of http.ListenAndServe
	// This ensures Read and Write timeouts are set to prevent DDoS (Slowloris attacks)
	// and dangling goroutines.
	server := &http.Server{
		Addr:         listenAddr,
		Handler:      newMux(botToken, accessToken, proxyEndpoint, healthcheckEndpoint),
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 10 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	shutdownTimeout := defaultShutdownTimeoutSeconds
	if v := os.Getenv("SHUTDOWN_TIMEOUT"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
			shutdownTimeout = parsed
		} else {
			log.Printf("Warning: invalid SHUTDOWN_TIMEOUT value %q, using default %ds", v, defaultShutdownTimeoutSeconds)
		}
	}

	// Run server in a separate goroutine so main can block on OS signal.
	serverErr := make(chan error, 1)
	go func() {
		log.Printf("Starting Telegram proxy server on %s", listenAddr)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			serverErr <- err
		}
	}()

	// Block until SIGINT or SIGTERM is received, or the server fails to start.
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-serverErr:
		log.Fatal("Server failed to start:", err)
	case sig := <-quit:
		log.Printf("Received signal %s, shutting down gracefully (timeout: %ds)...", sig, shutdownTimeout)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(shutdownTimeout)*time.Second)
	defer cancel()

	if err := server.Shutdown(ctx); err != nil {
		log.Fatal("Server forced to shutdown:", err)
	}
	log.Println("Server stopped.")
}
