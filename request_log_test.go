package mixin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/require"
)

func setupTestAPIHost(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	prevBaseURL := httpClient.BaseURL
	httpClient.SetBaseURL(srv.URL)
	t.Cleanup(func() {
		httpClient.SetBaseURL(prevBaseURL)
		srv.Close()
	})
	return srv
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureRequestLog(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	requestLogMu.Lock()
	prevWriter := requestLogWriter
	requestLogWriter = buf
	requestLogMu.Unlock()
	prevEnabled := requestLogEnabled.Load()
	UseRequestLog(true)
	t.Cleanup(func() {
		UseRequestLog(prevEnabled)
		requestLogMu.Lock()
		requestLogWriter = prevWriter
		requestLogMu.Unlock()
	})
	return buf
}

func parseLogLines(t *testing.T, output string) []string {
	t.Helper()
	var lines []string
	sc := bufio.NewScanner(strings.NewReader(output))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		if line := sc.Text(); line != "" {
			lines = append(lines, line)
		}
	}
	require.NoError(t, sc.Err())
	return lines
}

func parseLogEntries(t *testing.T, output string) []requestLogEntry {
	t.Helper()
	lines := parseLogLines(t, output)
	entries := make([]requestLogEntry, 0, len(lines))
	for i, line := range lines {
		var e requestLogEntry
		require.NoErrorf(t, json.Unmarshal([]byte(line), &e), "line %d is invalid JSON: %q", i+1, line)
		entries = append(entries, e)
	}
	return entries
}

func TestRequestLog_DefaultDisabledAndToggle(t *testing.T) {
	setupTestAPIHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		_, _ = w.Write([]byte(`{"data":{}}`))
	})

	buf := &syncBuffer{}
	requestLogMu.Lock()
	prevWriter := requestLogWriter
	requestLogWriter = buf
	requestLogMu.Unlock()
	prevEnabled := requestLogEnabled.Load()
	t.Cleanup(func() {
		UseRequestLog(prevEnabled)
		requestLogMu.Lock()
		requestLogWriter = prevWriter
		requestLogMu.Unlock()
	})

	UseRequestLog(false)
	client := NewFromAccessToken("token")
	require.NoError(t, client.Get(WithRequestID(context.Background(), "disabled-1"), "/first", nil, nil))
	require.Empty(t, buf.String())

	UseRequestLog(true)
	require.NoError(t, client.Get(WithRequestID(context.Background(), "enabled-1"), "/second", nil, nil))

	UseRequestLog(false)
	require.NoError(t, client.Get(WithRequestID(context.Background(), "disabled-2"), "/third", nil, nil))

	entries := parseLogEntries(t, buf.String())
	require.Len(t, entries, 1)
	require.Equal(t, "enabled-1", entries[0].RequestID)
}

func TestRequestLog_SuccessAndQueryParams(t *testing.T) {
	setupTestAPIHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		time.Sleep(5 * time.Millisecond)
		_, _ = w.Write([]byte(`{"data":{"ok":true}}`))
	})
	buf := captureRequestLog(t)

	client := NewFromAccessToken("token")
	ctx := WithRequestID(context.Background(), "req-success-1")
	var out map[string]bool
	err := client.Get(ctx, "/safe/outputs", map[string]string{
		"limit": "100",
		"state": "unspent",
	}, &out)
	require.NoError(t, err)
	require.True(t, out["ok"])

	lines := parseLogLines(t, buf.String())
	require.Len(t, lines, 1)
	require.NotContains(t, lines[0], `\u0026`, "query separator & must not be HTML-escaped")

	var raw map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &raw))
	_, hasErrCode := raw["error_code"]
	_, hasErrMsg := raw["error_message"]
	require.False(t, hasErrCode)
	require.False(t, hasErrMsg)

	entries := parseLogEntries(t, buf.String())
	e := entries[0]
	parsedTime, err := time.Parse(time.RFC3339Nano, e.Time)
	require.NoError(t, err)
	require.Equal(t, time.UTC, parsedTime.Location())
	require.True(t, strings.HasSuffix(e.Time, "Z"))
	require.Equal(t, currentProcessPath(), e.Process)
	require.True(t, filepath.IsAbs(e.Process))
	require.Equal(t, http.MethodGet, e.Method)
	require.Equal(t, "/safe/outputs?limit=100&state=unspent", e.Path)
	require.Equal(t, "req-success-1", e.RequestID)
	require.Equal(t, http.StatusOK, e.Status)
	require.NotNil(t, e.DurationMs)
	require.GreaterOrEqual(t, *e.DurationMs, int64(5))
	require.Zero(t, e.ErrorCode)
	require.Empty(t, e.ErrorMessage)
}

func TestRequestLog_MixinErrorOnHTTP200(t *testing.T) {
	setupTestAPIHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"error":{"status":400,"code":20117,"description":"Insufficient balance."}}`))
	})
	buf := captureRequestLog(t)

	client := NewFromAccessToken("token")
	ctx := WithRequestID(context.Background(), "req-mixin-err")
	err := client.Post(ctx, "/safe/transactions", map[string]string{"a": "b"}, nil)
	require.Error(t, err)
	require.True(t, IsErrorCodes(err, InsufficientBalance))

	entries := parseLogEntries(t, buf.String())
	require.Len(t, entries, 1)
	e := entries[0]
	require.Equal(t, http.MethodPost, e.Method)
	require.Equal(t, "/safe/transactions", e.Path)
	require.Equal(t, "req-mixin-err", e.RequestID)
	require.Equal(t, http.StatusOK, e.Status)
	require.Equal(t, InsufficientBalance, e.ErrorCode)
	require.Equal(t, "Insufficient balance.", e.ErrorMessage)
}

func TestRequestLog_NonJSONHTTPError(t *testing.T) {
	setupTestAPIHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`<html>Bad Gateway</html>`))
	})
	buf := captureRequestLog(t)

	client := NewFromAccessToken("token")
	ctx := WithRequestID(context.Background(), "req-502")
	err := client.Get(ctx, "/me", nil, nil)
	require.Error(t, err)

	lines := parseLogLines(t, buf.String())
	require.Len(t, lines, 1)
	var raw map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &raw))
	_, hasErrCode := raw["error_code"]
	require.False(t, hasErrCode)

	entries := parseLogEntries(t, buf.String())
	e := entries[0]
	require.Equal(t, http.StatusBadGateway, e.Status)
	require.Zero(t, e.ErrorCode)
	require.Equal(t, "502 Bad Gateway", e.ErrorMessage)
	require.Equal(t, "req-502", e.RequestID)
}

func TestRequestLog_InvalidJSONOnHTTP200(t *testing.T) {
	setupTestAPIHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "oops")
	})
	buf := captureRequestLog(t)

	client := NewFromAccessToken("token")

	// 1. SDK JSON call (Client.Get) logs decode error on invalid JSON
	err := client.Get(WithRequestID(context.Background(), "req-bad-json"), "/bad", nil, nil)
	require.Error(t, err)

	// 2. Raw Resty call (Client.Request) allows non-JSON HTTP 200 without logging an error
	_, err = client.Request(WithRequestID(context.Background(), "req-raw-text")).Get("/raw")
	require.NoError(t, err)

	entries := parseLogEntries(t, buf.String())
	require.Len(t, entries, 2)

	require.Equal(t, "req-bad-json", entries[0].RequestID)
	require.Equal(t, http.StatusOK, entries[0].Status)
	require.Zero(t, entries[0].ErrorCode)
	require.Contains(t, entries[0].ErrorMessage, "invalid character")

	require.Equal(t, "req-raw-text", entries[1].RequestID)
	require.Equal(t, http.StatusOK, entries[1].Status)
	require.Zero(t, entries[1].ErrorCode)
	require.Empty(t, entries[1].ErrorMessage)
}

type failingVerifier struct{}

func (failingVerifier) Verify(*resty.Response) error {
	return errors.New("bad signature")
}

func TestRequestLog_ResponseVerificationErrors(t *testing.T) {
	setupTestAPIHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/mismatch" {
			w.Header().Set(xRequestID, "wrong-id")
		} else {
			w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		}
		_, _ = w.Write([]byte(`{"data":{}}`))
	})
	buf := captureRequestLog(t)

	client := NewFromAccessToken("token")

	// 1. X-Request-Id mismatch
	err := client.Get(WithRequestID(context.Background(), "req-mismatch"), "/mismatch", nil, nil)
	require.Error(t, err)

	// 2. Verifier failure
	client.Verifier = failingVerifier{}
	err = client.Get(WithRequestID(context.Background(), "req-verify-fail"), "/verify", nil, nil)
	require.ErrorIs(t, err, ErrResponseVerifyFailed)

	entries := parseLogEntries(t, buf.String())
	require.Len(t, entries, 2)

	require.Equal(t, "/mismatch", entries[0].Path)
	require.Equal(t, "req-mismatch", entries[0].RequestID)
	require.Equal(t, http.StatusOK, entries[0].Status)
	require.Zero(t, entries[0].ErrorCode)
	require.Contains(t, entries[0].ErrorMessage, "mismatch")

	require.Equal(t, "/verify", entries[1].Path)
	require.Equal(t, "req-verify-fail", entries[1].RequestID)
	require.Equal(t, http.StatusOK, entries[1].Status)
	require.Zero(t, entries[1].ErrorCode)
	require.Equal(t, ErrResponseVerifyFailed.Error(), entries[1].ErrorMessage)
}

func TestRequestLog_TransportError(t *testing.T) {
	prevTransport := GetClient().Transport
	GetClient().Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("dial tcp: connection refused")
	})
	t.Cleanup(func() {
		GetClient().Transport = prevTransport
	})
	buf := captureRequestLog(t)

	client := NewFromAccessToken("token")
	ctx := WithRequestID(context.Background(), "req-net-err")
	err := client.Post(ctx, "/safe/outputs?limit=5", map[string]int{"x": 1}, nil)
	require.Error(t, err)

	entries := parseLogEntries(t, buf.String())
	require.Len(t, entries, 1)
	e := entries[0]
	require.Equal(t, http.MethodPost, e.Method)
	require.Equal(t, "/safe/outputs?limit=5", e.Path)
	require.Equal(t, "req-net-err", e.RequestID)
	require.Zero(t, e.Status)
	require.Zero(t, e.ErrorCode)
	require.Contains(t, e.ErrorMessage, "connection refused")
	require.NotNil(t, e.DurationMs)
	require.GreaterOrEqual(t, *e.DurationMs, int64(0))
}

func TestRequestLog_ConcurrentWrites(t *testing.T) {
	setupTestAPIHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		_, _ = w.Write([]byte(`{"data":{"ok":true}}`))
	})
	buf := captureRequestLog(t)

	client := NewFromAccessToken("token")
	const total = 50
	var wg sync.WaitGroup
	errCh := make(chan error, total)
	for i := range total {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx := WithRequestID(context.Background(), fmt.Sprintf("concurrent-%d", idx))
			errCh <- client.Get(ctx, "/concurrent", map[string]string{"i": fmt.Sprintf("%d", idx)}, nil)
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		require.NoError(t, err)
	}

	entries := parseLogEntries(t, buf.String())
	require.Len(t, entries, total)
	seen := make(map[string]struct{}, total)
	for _, e := range entries {
		require.Equal(t, http.StatusOK, e.Status)
		seen[e.RequestID] = struct{}{}
	}
	require.Len(t, seen, total)
}

func TestRequestLog_EnvEnableWritesToStdout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		_, _ = w.Write([]byte(`{"data":{"ok":true}}`))
	}))
	defer srv.Close()

	runHelper := func(envVal string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestRequestLogStdoutHelper$")
		env := append(os.Environ(),
			"GO_WANT_STDOUT_HELPER=1",
			"HELPER_API_URL="+srv.URL,
		)
		if envVal != "" {
			env = append(env, "MIXIN_SDK_REQUEST_LOG="+envVal)
		} else {
			env = append(env, "MIXIN_SDK_REQUEST_LOG=")
		}
		cmd.Env = env
		var stdout bytes.Buffer
		cmd.Stdout = &stdout
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		require.NoErrorf(t, cmd.Run(), "helper failed: stderr=%s", stderr.String())
		return stdout.String()
	}

	// Default (unset): no JSON request log line written to stdout
	defaultOut := runHelper("")
	require.NotContains(t, defaultOut, `"request_id":"env-stdout-req"`)

	// Explicit false: no JSON request log line written to stdout
	falseOut := runHelper("false")
	require.NotContains(t, falseOut, `"request_id":"env-stdout-req"`)

	// Enabled via MIXIN_SDK_REQUEST_LOG=true: valid JSON line written to os.Stdout
	trueOut := runHelper("true")
	var found *requestLogEntry
	for _, line := range parseLogLines(t, trueOut) {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var e requestLogEntry
		if err := json.Unmarshal([]byte(line), &e); err == nil && e.RequestID == "env-stdout-req" {
			found = &e
			break
		}
	}
	require.NotNil(t, found, "expected JSON log line in stdout, got: %s", trueOut)
	require.Equal(t, http.MethodGet, found.Method)
	require.Equal(t, "/stdout-check?k=v", found.Path)
	require.Equal(t, http.StatusOK, found.Status)
	require.True(t, filepath.IsAbs(found.Process))
}

func TestRequestLogStdoutHelper(t *testing.T) {
	if os.Getenv("GO_WANT_STDOUT_HELPER") != "1" {
		return
	}

	httpClient.SetBaseURL(os.Getenv("HELPER_API_URL"))
	client := NewFromAccessToken("token")
	require.NoError(t, client.Get(WithRequestID(context.Background(), "env-stdout-req"), "/stdout-check", map[string]string{"k": "v"}, nil))
}
