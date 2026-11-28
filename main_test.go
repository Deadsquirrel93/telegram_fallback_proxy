package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

const (
	testBotToken    = "123456:SECRET-bot-token"
	testAccessToken = "access-secret"
	testProxyPath   = "/proxy"
	testHealthPath  = "/healthz"
)

type telegramCall struct {
	Path string
	Body telegramPayload
	Raw  string
}

// fakeTelegram points telegramAPI at a local server that answers every call
// with status and body, and records what it received.
func fakeTelegram(t *testing.T, status int, body string) *[]telegramCall {
	t.Helper()
	calls := &[]telegramCall{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var p telegramPayload
		_ = json.Unmarshal(raw, &p)
		*calls = append(*calls, telegramCall{Path: r.URL.Path, Body: p, Raw: string(raw)})
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	setTelegramAPI(t, srv.URL)
	return calls
}

// unreachableTelegram points telegramAPI at a port nobody listens on.
func unreachableTelegram(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	setTelegramAPI(t, url)
}

func setTelegramAPI(t *testing.T, url string) {
	old := telegramAPI
	telegramAPI = url
	t.Cleanup(func() { telegramAPI = old })
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(io.Discard) })
	return &buf
}

func do(method, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("X-Access-Token", token)
	}
	rec := httptest.NewRecorder()
	newMux(testBotToken, testAccessToken, testProxyPath, testHealthPath).ServeHTTP(rec, req)
	return rec
}

const validBody = `{"chat_id":"42","message":"hello"}`

func TestProxyRejectsBadRequests(t *testing.T) {
	calls := fakeTelegram(t, http.StatusOK, `{"ok":true}`)

	tests := []struct {
		name, method, token, body string
		want                      int
	}{
		{"wrong method", http.MethodGet, testAccessToken, validBody, http.StatusMethodNotAllowed},
		{"no token", http.MethodPost, "", validBody, http.StatusUnauthorized},
		{"wrong token", http.MethodPost, "nope", validBody, http.StatusUnauthorized},
		{"token prefix", http.MethodPost, testAccessToken[:5], validBody, http.StatusUnauthorized},
		{"invalid json", http.MethodPost, testAccessToken, `{`, http.StatusBadRequest},
		{"missing chat_id", http.MethodPost, testAccessToken, `{"message":"hi"}`, http.StatusBadRequest},
		{"missing message", http.MethodPost, testAccessToken, `{"chat_id":"42"}`, http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := do(tt.method, testProxyPath, tt.token, tt.body).Code; got != tt.want {
				t.Fatalf("status = %d, want %d", got, tt.want)
			}
		})
	}
	if len(*calls) != 0 {
		t.Fatalf("telegram must not be called for rejected requests, got %d calls", len(*calls))
	}
}

func TestProxySendsMessage(t *testing.T) {
	calls := fakeTelegram(t, http.StatusOK, `{"ok":true}`)

	rec := do(http.MethodPost, testProxyPath, testAccessToken, validBody)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body %q", rec.Code, rec.Body)
	}
	wantPath, wantBody := "/bot"+testBotToken+"/sendMessage", telegramPayload{ChatID: "42", Text: "hello"}
	if len(*calls) != 1 || (*calls)[0].Path != wantPath || (*calls)[0].Body != wantBody {
		t.Fatalf("telegram calls = %+v, want one %s with %+v", *calls, wantPath, wantBody)
	}
	// Without parse_mode the text must stay plain, exactly as before the field existed.
	if strings.Contains((*calls)[0].Raw, "parse_mode") {
		t.Fatalf("parse_mode must be omitted when not given, sent %s", (*calls)[0].Raw)
	}
}

func TestProxyPassesParseMode(t *testing.T) {
	calls := fakeTelegram(t, http.StatusOK, `{"ok":true}`)

	rec := do(http.MethodPost, testProxyPath, testAccessToken, `{"chat_id":"42","message":"<b>hi</b>","parse_mode":"HTML"}`)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body %q", rec.Code, rec.Body)
	}
	if got := (*calls)[0].Body; got.ParseMode != "HTML" || got.Text != "<b>hi</b>" {
		t.Fatalf("sent %+v, want parse_mode HTML and untouched text", got)
	}
}

func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

func TestProxyTruncatesLongPlainText(t *testing.T) {
	tests := []struct {
		name, message string
		want          string // "" means: must arrive unchanged
	}{
		{"exactly the limit is untouched", strings.Repeat("a", 4096), ""},
		{"one over the limit is cut", strings.Repeat("a", 4097), strings.Repeat("a", 4095) + "…"},
		{"cyrillic counts as one unit", strings.Repeat("я", 5000), strings.Repeat("я", 4095) + "…"},
		// Emoji take two UTF-16 units; a pair must never be split in half.
		{"emoji are not split", "a" + strings.Repeat("😀", 2100), "a" + strings.Repeat("😀", 2047) + "…"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := fakeTelegram(t, http.StatusOK, `{"ok":true}`)
			body, _ := json.Marshal(TelegramRequest{ChatID: "42", Message: tt.message})

			rec := do(http.MethodPost, testProxyPath, testAccessToken, string(body))

			if rec.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want 204", rec.Code)
			}
			want := tt.want
			if want == "" {
				want = tt.message
			}
			got := (*calls)[0].Body.Text
			if got != want {
				t.Fatalf("sent %d UTF-16 units ending %q, want %d ending %q",
					utf16Len(got), got[max(0, len(got)-12):], utf16Len(want), want[max(0, len(want)-12):])
			}
			if utf16Len(got) > 4096 {
				t.Fatalf("sent %d UTF-16 units, over Telegram's 4096 limit", utf16Len(got))
			}
		})
	}
}

func TestProxyDoesNotTruncateFormattedText(t *testing.T) {
	// Cutting HTML/Markdown could leave an unclosed tag that Telegram rejects
	// with a confusing error, so formatted text goes through as is.
	calls := fakeTelegram(t, http.StatusOK, `{"ok":true}`)
	long := "<b>" + strings.Repeat("a", 5000) + "</b>"
	body, _ := json.Marshal(map[string]string{"chat_id": "42", "message": long, "parse_mode": "HTML"})

	do(http.MethodPost, testProxyPath, testAccessToken, string(body))

	if got := (*calls)[0].Body.Text; got != long {
		t.Fatalf("formatted text was changed: sent %d bytes, want %d", len(got), len(long))
	}
}

func TestProxyTelegramErrors(t *testing.T) {
	tests := []struct {
		name           string
		tgStatus       int
		tgBody         string
		want           int
		wantBody       string
		wantRetryAfter string
	}{
		{
			name:     "chat not found is the caller's fault",
			tgStatus: 400, tgBody: `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`,
			want: 400, wantBody: "Bad Request: chat not found",
		},
		{
			name:     "bot blocked by user",
			tgStatus: 403, tgBody: `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`,
			want: 403, wantBody: "Forbidden: bot was blocked by the user",
		},
		{
			name:     "rate limit passes retry_after through",
			tgStatus: 429, tgBody: `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 7","parameters":{"retry_after":7}}`,
			want: 429, wantBody: "Too Many Requests", wantRetryAfter: "7",
		},
		{
			// A bad bot token is our misconfiguration, not the caller's auth failure.
			name:     "invalid bot token is a server error",
			tgStatus: 401, tgBody: `{"ok":false,"error_code":401,"description":"Unauthorized"}`,
			want: 500,
		},
		{
			name:     "telegram outage",
			tgStatus: 502, tgBody: `<html>Bad Gateway</html>`,
			want: 500,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakeTelegram(t, tt.tgStatus, tt.tgBody)
			captureLog(t)

			rec := do(http.MethodPost, testProxyPath, testAccessToken, validBody)

			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d; body %q", rec.Code, tt.want, rec.Body)
			}
			if !strings.Contains(rec.Body.String(), tt.wantBody) {
				t.Fatalf("body %q does not contain %q", rec.Body, tt.wantBody)
			}
			if got := rec.Header().Get("Retry-After"); got != tt.wantRetryAfter {
				t.Fatalf("Retry-After = %q, want %q", got, tt.wantRetryAfter)
			}
		})
	}
}

func TestBotTokenNeverReachesLogsOrClient(t *testing.T) {
	tests := []struct{ name, method, path string }{
		{"proxy", http.MethodPost, testProxyPath},
		{"healthcheck", http.MethodGet, testHealthPath},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			unreachableTelegram(t)
			logs := captureLog(t)

			rec := do(tt.method, tt.path, testAccessToken, validBody)

			if rec.Code < 500 {
				t.Fatalf("status = %d, want 5xx", rec.Code)
			}
			if logs.Len() == 0 {
				t.Fatal("expected the failure to be logged")
			}
			for where, text := range map[string]string{"log": logs.String(), "response": rec.Body.String()} {
				if strings.Contains(text, testBotToken) {
					t.Fatalf("bot token leaked into %s: %q", where, text)
				}
			}
		})
	}
}

func TestProxyStopsWhenClientGoesAway(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release // hang like a stuck Telegram until the test ends
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) }) // runs before srv.Close
	setTelegramAPI(t, srv.URL)
	captureLog(t)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, testProxyPath, strings.NewReader(validBody)).WithContext(ctx)
	req.Header.Set("X-Access-Token", testAccessToken)

	start := time.Now()
	newMux(testBotToken, testAccessToken, testProxyPath, testHealthPath).ServeHTTP(httptest.NewRecorder(), req)

	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("handler kept waiting on Telegram for %s after the client left", elapsed)
	}
}

func TestHealthcheck(t *testing.T) {
	tests := []struct {
		name, method, token string
		tgStatus            int
		want                int
		wantJSON            map[string]string
	}{
		{"healthy", http.MethodGet, testAccessToken, 200, 200, map[string]string{"status": "ok", "telegram": "ok"}},
		{"telegram rejects token", http.MethodGet, testAccessToken, 401, 503, map[string]string{"status": "degraded", "telegram": "unavailable"}},
		{"no token", http.MethodGet, "", 200, 401, nil},
		{"wrong method", http.MethodPost, testAccessToken, 200, 405, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := fakeTelegram(t, tt.tgStatus, `{"ok":true}`)
			captureLog(t)

			rec := do(tt.method, testHealthPath, tt.token, "")

			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d", rec.Code, tt.want)
			}
			if tt.wantJSON == nil {
				if len(*calls) != 0 {
					t.Fatalf("telegram must not be called, got %d calls", len(*calls))
				}
				return
			}
			var got map[string]string
			if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if got["status"] != tt.wantJSON["status"] || got["telegram"] != tt.wantJSON["telegram"] {
				t.Fatalf("body = %v, want %v", got, tt.wantJSON)
			}
			if len(*calls) != 1 || (*calls)[0].Path != "/bot"+testBotToken+"/getMe" {
				t.Fatalf("telegram calls = %+v, want one getMe", *calls)
			}
		})
	}
}

func TestNormalizeListenAddr(t *testing.T) {
	for in, want := range map[string]string{"": ":8080", " 9090 ": ":9090", ":7000": ":7000"} {
		if got := normalizeListenAddr(in); got != want {
			t.Errorf("normalizeListenAddr(%q) = %q, want %q", in, got, want)
		}
	}
}
