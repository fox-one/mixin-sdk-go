package mixin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/require"
)

func TestTelegramErrorHook_Status200MixinError(t *testing.T) {
	received := make(chan telegramSendMessagePayload, 4)
	var receivedPath atomic.Value

	tgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedPath.Store(r.URL.Path)
		var payload telegramSendMessagePayload
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		received <- payload
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(tgServer.Close)

	mixinServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"error":{"status":202,"code":20117,"description":"Insufficient balance.","extra":{"asset":"btc","pin":"extra-pin-secret"}}}`))
	}))
	t.Cleanup(mixinServer.Close)

	notifier := newTelegramErrorNotifier(telegramErrorConfig{
		token:       "test-bot-token",
		chatID:      "-100123456",
		apiBase:     tgServer.URL,
		processName: "wallet-daemon",
		hostname:    "prod-host-01",
		queueSize:   8,
		minInterval: 0,
		httpClient:  tgServer.Client(),
	})
	t.Cleanup(notifier.stop)

	client := resty.New().
		SetBaseURL(mixinServer.URL).
		OnAfterResponse(notifier.afterResponseHook)

	resp, err := client.R().
		SetHeader(xRequestID, "req-12345").
		SetHeader("Authorization", "Bearer super-secret-jwt").
		SetQueryParam("asset", "btc").
		SetQueryParam("access_token", "url-secret-token").
		SetBody(map[string]any{
			"amount":     "1.5",
			"pin":        "encrypted-pin",
			"pin_base64": "encrypted-pin-b64",
			"nested": map[string]any{
				"client_secret": "top-secret",
				"trace_id":      "trace-abc",
				"timestamp":     uint64(1735689600123456789),
			},
		}).
		Post("/safe/transactions")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode())

	select {
	case msg := <-received:
		require.Equal(t, "/bottest-bot-token/sendMessage", receivedPath.Load())
		require.Equal(t, "-100123456", msg.ChatID)
		require.Equal(t, "HTML", msg.ParseMode)
		require.True(t, msg.DisableWebPagePreview)

		require.Contains(t, msg.Text, "wallet-daemon")
		require.Contains(t, msg.Text, "prod-host-01")
		require.Contains(t, msg.Text, "POST ")
		require.Contains(t, msg.Text, "/safe/transactions")
		require.Contains(t, msg.Text, "asset=btc")
		require.Contains(t, msg.Text, "req-12345")
		require.Contains(t, msg.Text, "[202/20117] Insufficient balance.")
		require.Contains(t, msg.Text, "trace-abc")
		require.Contains(t, msg.Text, "1735689600123456789")
		require.Contains(t, msg.Text, tgRedactedValue)

		require.NotContains(t, msg.Text, "super-secret-jwt")
		require.NotContains(t, msg.Text, "url-secret-token")
		require.NotContains(t, msg.Text, "encrypted-pin")
		require.NotContains(t, msg.Text, "top-secret")
		require.NotContains(t, msg.Text, "extra-pin-secret")
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for telegram notification")
	}
}

func TestTelegramErrorHook_DoesNotFireOnNonMatchingResponses(t *testing.T) {
	var tgCalls atomic.Int32
	tgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tgCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(tgServer.Close)

	mixinServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/ok-data":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":{"user_id":"u1"}}`))
		case "/ok-zero-error":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"error":{"status":200,"code":0,"description":""},"data":{}}`))
		case "/ok-non-json":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`plain text response`))
		case "/http-500-error":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"status":500,"code":500,"description":"Internal server error"}}`))
		case "/http-401-error":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"status":401,"code":401,"description":"Unauthorized"}}`))
		}
	}))
	t.Cleanup(mixinServer.Close)

	notifier := newTelegramErrorNotifier(telegramErrorConfig{
		token:       "tok",
		chatID:      "chat",
		apiBase:     tgServer.URL,
		processName: "proc",
		hostname:    "host",
		queueSize:   8,
		minInterval: 0,
		httpClient:  tgServer.Client(),
	})
	t.Cleanup(notifier.stop)

	client := resty.New().
		SetBaseURL(mixinServer.URL).
		OnAfterResponse(notifier.afterResponseHook)

	for _, path := range []string{"/ok-data", "/ok-zero-error", "/ok-non-json", "/http-500-error", "/http-401-error"} {
		_, err := client.R().Get(path)
		require.NoError(t, err)
	}

	time.Sleep(150 * time.Millisecond)
	require.Equal(t, int32(0), tgCalls.Load())
}

func TestTelegramErrorHook_TruncatesLongAndEscapedContent(t *testing.T) {
	received := make(chan telegramSendMessagePayload, 1)
	tgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload telegramSendMessagePayload
		_ = json.NewDecoder(r.Body).Decode(&payload)
		received <- payload
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(tgServer.Close)

	longDesc := strings.Repeat(`<script>"&"`, 300)
	mixinServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"status":      202,
				"code":        10002,
				"description": longDesc,
				"extra": map[string]any{
					"detail": strings.Repeat(`"<>&"`, 600),
				},
			},
		})
	}))
	t.Cleanup(mixinServer.Close)

	notifier := newTelegramErrorNotifier(telegramErrorConfig{
		token:       "tok",
		chatID:      "chat",
		apiBase:     tgServer.URL,
		processName: "proc",
		hostname:    "host",
		queueSize:   4,
		minInterval: 0,
		httpClient:  tgServer.Client(),
	})
	t.Cleanup(notifier.stop)

	client := resty.New().
		SetBaseURL(mixinServer.URL).
		OnAfterResponse(notifier.afterResponseHook)

	_, err := client.R().
		SetBody(map[string]any{
			"payload": strings.Repeat(`"<>&"`, 1000),
		}).
		Post("/heavy")
	require.NoError(t, err)

	select {
	case msg := <-received:
		require.LessOrEqual(t, utf8.RuneCountInString(msg.Text), tgMaxMessageRunes)
		require.NotContains(t, msg.Text, "<script>")
		require.Contains(t, msg.Text, "&lt;script&gt;")
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for telegram notification")
	}
}

func TestTelegramErrorHook_RateLimitAndQueueDropAndFailureSilence(t *testing.T) {
	timestamps := make(chan time.Time, 8)
	tgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		timestamps <- time.Now()
		// Simulate TG server error to ensure business call is unaffected.
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(tgServer.Close)

	mixinServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"error":{"status":202,"code":20119,"description":"Invalid PIN"}}`))
	}))
	t.Cleanup(mixinServer.Close)

	minInterval := 80 * time.Millisecond
	notifier := newTelegramErrorNotifier(telegramErrorConfig{
		token:       "tok",
		chatID:      "chat",
		apiBase:     tgServer.URL,
		processName: "proc",
		hostname:    "host",
		queueSize:   2,
		minInterval: minInterval,
		httpClient:  tgServer.Client(),
	})
	t.Cleanup(notifier.stop)

	client := resty.New().
		SetBaseURL(mixinServer.URL).
		OnAfterResponse(notifier.afterResponseHook)

	// Burst 6 requests into queue of size 2; none should block or fail.
	start := time.Now()
	for i := 0; i < 6; i++ {
		resp, err := client.R().Get("/burst")
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode())
	}
	require.Less(t, time.Since(start), 2*time.Second)

	var t1, t2 time.Time
	select {
	case t1 = <-timestamps:
	case <-time.After(2 * time.Second):
		t.Fatal("expected first notification")
	}
	select {
	case t2 = <-timestamps:
	case <-time.After(2 * time.Second):
		t.Fatal("expected second notification")
	}
	require.GreaterOrEqual(t, t2.Sub(t1), minInterval-15*time.Millisecond)
}

func TestRegisterTelegramErrorHookFromEnv(t *testing.T) {
	t.Run("unset env registers nothing", func(t *testing.T) {
		t.Setenv(envTelegramBotToken, "")
		t.Setenv(envTelegramChatID, "")

		c := resty.New()
		n := registerTelegramErrorHookFromEnv(c)
		require.Nil(t, n)
	})

	t.Run("partial env registers nothing", func(t *testing.T) {
		t.Setenv(envTelegramBotToken, "only-token")
		t.Setenv(envTelegramChatID, "")

		c := resty.New()
		n := registerTelegramErrorHookFromEnv(c)
		require.Nil(t, n)
	})

	t.Run("both env set registers hook", func(t *testing.T) {
		t.Setenv(envTelegramBotToken, "tok")
		t.Setenv(envTelegramChatID, "chat")

		c := resty.New()
		n := registerTelegramErrorHookFromEnv(c)
		require.NotNil(t, n)
		t.Cleanup(n.stop)
	})
}
