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

func captureRequestLog(t *testing.T, level RequestLogLevel) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	requestLogMu.Lock()
	prevWriter := requestLogWriter
	prevLevel := currentRequestLogLevel()
	requestLogMu.Unlock()

	UseRequestLog(level, buf)
	t.Cleanup(func() {
		if prevLevel > RequestLogOff {
			UseRequestLog(prevLevel, prevWriter)
		} else {
			UseRequestLog(RequestLogOff)
		}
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

func TestParseRequestLogLevel(t *testing.T) {
	cases := []struct {
		raw  string
		want RequestLogLevel
		ok   bool
	}{
		{"0", RequestLogOff, true},
		{"off", RequestLogOff, true},
		{"OFF", RequestLogOff, true},
		{" none ", RequestLogOff, true},
		{"1", RequestLogError, true},
		{"error", RequestLogError, true},
		{" Error ", RequestLogError, true},
		{"2", RequestLogAll, true},
		{"all", RequestLogAll, true},
		{" ALL ", RequestLogAll, true},
		{"", RequestLogOff, false},
		{"3", RequestLogOff, false},
		{"invalid", RequestLogOff, false},
	}

	for _, tc := range cases {
		got, ok := parseRequestLogLevel(tc.raw)
		require.Equalf(t, tc.ok, ok, "raw=%q", tc.raw)
		require.Equalf(t, tc.want, got, "raw=%q", tc.raw)
	}
}

func TestRequestLog_LevelsAndWriters(t *testing.T) {
	setupTestAPIHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		if r.URL.Path == "/ok" {
			_, _ = w.Write([]byte(`{"data":{"ok":true}}`))
			return
		}
		_, _ = w.Write([]byte(`{"error":{"status":401,"code":401,"description":"Unauthorized."}}`))
	})

	buf1 := &syncBuffer{}
	buf2 := &syncBuffer{}
	t.Cleanup(func() { UseRequestLog(RequestLogOff) })

	client := NewFromAccessToken("token")

	// 1. Off: neither success nor error logged
	UseRequestLog(RequestLogOff)
	require.NoError(t, client.Get(WithRequestID(context.Background(), "off-ok"), "/ok", nil, nil))
	require.Error(t, client.Get(WithRequestID(context.Background(), "off-err"), "/err", nil, nil))
	require.Empty(t, buf1.String())

	// 2. Error: only error logged
	UseRequestLog(RequestLogError, buf1)
	require.NoError(t, client.Get(WithRequestID(context.Background(), "err-level-ok"), "/ok", nil, nil))
	require.Error(t, client.Get(WithRequestID(context.Background(), "err-level-fail"), "/err", nil, nil))

	// 3. All with multiple writers: both success and error logged to both writers
	UseRequestLog(RequestLogAll, buf1, buf2)
	require.NoError(t, client.Get(WithRequestID(context.Background(), "all-level-ok"), "/ok", nil, nil))
	require.Error(t, client.Get(WithRequestID(context.Background(), "all-level-fail"), "/err", nil, nil))

	// 4. Off again
	UseRequestLog(RequestLogOff)
	require.Error(t, client.Get(WithRequestID(context.Background(), "off-after"), "/err", nil, nil))

	e1 := parseLogEntries(t, buf1.String())
	require.Len(t, e1, 3)
	require.Equal(t, "err-level-fail", e1[0].RequestID)
	require.Equal(t, "all-level-ok", e1[1].RequestID)
	require.Equal(t, "all-level-fail", e1[2].RequestID)

	e2 := parseLogEntries(t, buf2.String())
	require.Len(t, e2, 2)
	require.Equal(t, "all-level-ok", e2[0].RequestID)
	require.Equal(t, "all-level-fail", e2[1].RequestID)

	// Enabling without writer defaults back to os.Stderr
	UseRequestLog(RequestLogError)
	requestLogMu.Lock()
	gotWriter := requestLogWriter
	requestLogMu.Unlock()
	require.Equal(t, os.Stderr, gotWriter)
}

func TestRequestLog_AllLevelLogsSuccessAndOmitsErrorFields(t *testing.T) {
	setupTestAPIHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		time.Sleep(5 * time.Millisecond)
		_, _ = w.Write([]byte(`{"data":{"ok":true}}`))
	})
	buf := captureRequestLog(t, RequestLogAll)

	client := NewFromAccessToken("token")
	var out map[string]bool
	err := client.Get(WithRequestID(context.Background(), "req-all-ok"), "/safe/outputs", map[string]string{
		"limit": "10",
		"state": "unspent",
	}, &out)
	require.NoError(t, err)
	require.True(t, out["ok"])

	lines := parseLogLines(t, buf.String())
	require.Len(t, lines, 1)
	require.NotContains(t, lines[0], `\u0026`)

	var raw map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &raw))
	_, hasCode := raw["mixin_error_code"]
	_, hasMsg := raw["mixin_error_message"]
	_, hasProcess := raw["process"]
	require.False(t, hasCode)
	require.False(t, hasMsg)
	require.False(t, hasProcess)

	entries := parseLogEntries(t, buf.String())
	e := entries[0]
	require.Equal(t, http.MethodGet, e.Method)
	require.Equal(t, "/safe/outputs?limit=10&state=unspent", e.Path)
	require.Equal(t, "req-all-ok", e.RequestID)
	require.Equal(t, httpClient.Header.Get("User-Agent"), e.UserAgent)
	require.NotEmpty(t, e.UserAgent)
	require.Equal(t, http.StatusOK, e.Status)
	require.NotNil(t, e.DurationMs)
	require.GreaterOrEqual(t, *e.DurationMs, int64(5))
}

func TestRequestLog_MixinErrorOnHTTP200AndQueryParams(t *testing.T) {
	setupTestAPIHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		time.Sleep(5 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"error":{"status":400,"code":20117,"description":"Insufficient balance."}}`))
	})
	buf := captureRequestLog(t, RequestLogError)

	client := NewFromAccessToken("token")
	ctx := WithRequestID(context.Background(), "req-mixin-err")
	err := client.Get(ctx, "/safe/outputs", map[string]string{
		"limit": "100",
		"state": "unspent",
	}, nil)
	require.Error(t, err)
	require.True(t, IsErrorCodes(err, InsufficientBalance))

	lines := parseLogLines(t, buf.String())
	require.Len(t, lines, 1)
	require.NotContains(t, lines[0], `\u0026`, "query separator & must not be HTML-escaped")

	var raw map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &raw))
	_, hasProcess := raw["process"]
	require.False(t, hasProcess)
	_, hasMixinErrCode := raw["mixin_error_code"]
	_, hasMixinErrMsg := raw["mixin_error_message"]
	require.True(t, hasMixinErrCode)
	require.True(t, hasMixinErrMsg)

	entries := parseLogEntries(t, buf.String())
	e := entries[0]
	parsedTime, err := time.Parse(time.RFC3339Nano, e.Time)
	require.NoError(t, err)
	require.Equal(t, time.UTC, parsedTime.Location())
	require.True(t, strings.HasSuffix(e.Time, "Z"))
	require.Equal(t, http.MethodGet, e.Method)
	require.Equal(t, "/safe/outputs?limit=100&state=unspent", e.Path)
	require.Equal(t, "req-mixin-err", e.RequestID)
	require.Equal(t, httpClient.Header.Get("User-Agent"), e.UserAgent)
	require.Equal(t, http.StatusOK, e.Status)
	require.NotNil(t, e.DurationMs)
	require.GreaterOrEqual(t, *e.DurationMs, int64(5))
	require.Equal(t, InsufficientBalance, e.MixinErrorCode)
	require.Equal(t, "Insufficient balance.", e.MixinErrorMessage)
}

func TestRequestLog_NonJSONHTTPError(t *testing.T) {
	setupTestAPIHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`<html>Bad Gateway</html>`))
	})
	buf := captureRequestLog(t, RequestLogError)

	client := NewFromAccessToken("token")
	ctx := WithRequestID(context.Background(), "req-502")
	err := client.Get(ctx, "/me", nil, nil)
	require.Error(t, err)

	lines := parseLogLines(t, buf.String())
	require.Len(t, lines, 1)
	var raw map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &raw))
	_, hasErrCode := raw["mixin_error_code"]
	require.False(t, hasErrCode)

	entries := parseLogEntries(t, buf.String())
	e := entries[0]
	require.Equal(t, http.StatusBadGateway, e.Status)
	require.Zero(t, e.MixinErrorCode)
	require.Equal(t, "502 Bad Gateway", e.MixinErrorMessage)
	require.Equal(t, "req-502", e.RequestID)
}

func TestRequestLog_InvalidJSONOnHTTP200(t *testing.T) {
	setupTestAPIHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "oops")
	})
	buf := captureRequestLog(t, RequestLogError)

	client := NewFromAccessToken("token")
	err := client.Get(WithRequestID(context.Background(), "req-bad-json"), "/bad", nil, nil)
	require.Error(t, err)

	entries := parseLogEntries(t, buf.String())
	require.Len(t, entries, 1)

	require.Equal(t, "req-bad-json", entries[0].RequestID)
	require.Equal(t, http.StatusOK, entries[0].Status)
	require.Zero(t, entries[0].MixinErrorCode)
	require.Contains(t, entries[0].MixinErrorMessage, "invalid character")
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
	buf := captureRequestLog(t, RequestLogError)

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
	require.Zero(t, entries[0].MixinErrorCode)
	require.Contains(t, entries[0].MixinErrorMessage, "mismatch")

	require.Equal(t, "/verify", entries[1].Path)
	require.Equal(t, "req-verify-fail", entries[1].RequestID)
	require.Equal(t, http.StatusOK, entries[1].Status)
	require.Zero(t, entries[1].MixinErrorCode)
	require.Equal(t, ErrResponseVerifyFailed.Error(), entries[1].MixinErrorMessage)
}

func TestRequestLog_TransportError(t *testing.T) {
	prevTransport := GetClient().Transport
	GetClient().Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("dial tcp: connection refused")
	})
	t.Cleanup(func() {
		GetClient().Transport = prevTransport
	})
	buf := captureRequestLog(t, RequestLogError)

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
	require.Equal(t, httpClient.Header.Get("User-Agent"), e.UserAgent)
	require.Zero(t, e.Status)
	require.Zero(t, e.MixinErrorCode)
	require.Contains(t, e.MixinErrorMessage, "connection refused")
	require.NotNil(t, e.DurationMs)
	require.GreaterOrEqual(t, *e.DurationMs, int64(0))
}

func TestRequestLog_ConcurrentWrites(t *testing.T) {
	setupTestAPIHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		_, _ = w.Write([]byte(`{"error":{"status":400,"code":20117,"description":"Insufficient balance."}}`))
	})
	buf := captureRequestLog(t, RequestLogError)

	client := NewFromAccessToken("token")
	const total = 50
	var wg sync.WaitGroup
	for i := range total {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx := WithRequestID(context.Background(), fmt.Sprintf("concurrent-%d", idx))
			_ = client.Get(ctx, "/concurrent", map[string]string{"i": fmt.Sprintf("%d", idx)}, nil)
		}(i)
	}
	wg.Wait()

	entries := parseLogEntries(t, buf.String())
	require.Len(t, entries, total)
	seen := make(map[string]struct{}, total)
	for _, e := range entries {
		require.Equal(t, http.StatusOK, e.Status)
		require.Equal(t, InsufficientBalance, e.MixinErrorCode)
		seen[e.RequestID] = struct{}{}
	}
	require.Len(t, seen, total)
}

func TestRequestLog_EnvConfigWritesToStderr(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		if r.URL.Path == "/ok" {
			_, _ = w.Write([]byte(`{"data":{"ok":true}}`))
			return
		}
		_, _ = w.Write([]byte(`{"error":{"status":404,"code":404,"description":"Not found."}}`))
	}))
	defer srv.Close()

	runHelper := func(envVal string) (string, string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestRequestLogStderrHelper$")
		cmd.Env = append(os.Environ(),
			"GO_WANT_STDERR_HELPER=1",
			"HELPER_API_URL="+srv.URL,
			"MIXIN_SDK_REQUEST_LOG="+envVal,
		)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		require.NoErrorf(t, cmd.Run(), "helper failed (env=%q): stdout=%s stderr=%s", envVal, stdout.String(), stderr.String())
		return stdout.String(), stderr.String()
	}

	// Off: "", "0", "off"
	for _, val := range []string{"", "0", "off"} {
		_, errOut := runHelper(val)
		require.NotContains(t, errOut, `"request_id":"env-stderr-ok"`, "env=%q", val)
		require.NotContains(t, errOut, `"request_id":"env-stderr-fail"`, "env=%q", val)
	}

	// Error: "1", "error" -> only failed request in stderr, nothing in stdout
	for _, val := range []string{"1", "error"} {
		stdOut, errOut := runHelper(val)
		require.NotContains(t, stdOut, `"request_id":"env-stderr-fail"`, "env=%q", val)
		require.NotContains(t, errOut, `"request_id":"env-stderr-ok"`, "env=%q", val)
		require.Contains(t, errOut, `"request_id":"env-stderr-fail"`, "env=%q", val)
	}

	// All: "2", "all" -> both ok and fail in stderr
	for _, val := range []string{"2", "all"} {
		stdOut, errOut := runHelper(val)
		require.NotContains(t, stdOut, `"request_id":"env-stderr-ok"`, "env=%q", val)
		require.Contains(t, errOut, `"request_id":"env-stderr-ok"`, "env=%q", val)
		require.Contains(t, errOut, `"request_id":"env-stderr-fail"`, "env=%q", val)
	}
}

func TestRequestLogStderrHelper(t *testing.T) {
	if os.Getenv("GO_WANT_STDERR_HELPER") != "1" {
		return
	}

	httpClient.SetBaseURL(os.Getenv("HELPER_API_URL"))
	client := NewFromAccessToken("token")
	require.NoError(t, client.Get(WithRequestID(context.Background(), "env-stderr-ok"), "/ok", nil, nil))
	require.Error(t, client.Get(WithRequestID(context.Background(), "env-stderr-fail"), "/fail", map[string]string{"k": "v"}, nil))
}

func TestRequestLog_UserAgent(t *testing.T) {
	oldAgent := httpClient.Header.Get("User-Agent")
	t.Cleanup(func() {
		httpClient.SetHeader("User-Agent", oldAgent)
	})

	var receivedUAs []string
	setupTestAPIHost(t, func(w http.ResponseWriter, r *http.Request) {
		receivedUAs = append(receivedUAs, r.Header.Get("User-Agent"))
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		_, _ = w.Write([]byte(`{"data":{"ok":true}}`))
	})
	buf := captureRequestLog(t, RequestLogAll)

	client := NewFromAccessToken("token")

	// 1. Default UA
	require.NoError(t, client.Get(WithRequestID(context.Background(), "ua-default"), "/ok", nil, nil))

	// 2. Global override via UseUserAgent
	UseUserAgent("CustomApp/1.0")
	require.NoError(t, client.Get(WithRequestID(context.Background(), "ua-global"), "/ok", nil, nil))

	// 3. Per-request override
	resp, err := Request(WithRequestID(context.Background(), "ua-per-req")).
		SetHeader("User-Agent", "PerRequest/2.0").
		Get("/ok")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode())

	lines := parseLogLines(t, buf.String())
	require.Len(t, lines, 3)
	require.Len(t, receivedUAs, 3)

	wantUAs := []string{oldAgent, "CustomApp/1.0", "PerRequest/2.0"}
	entries := parseLogEntries(t, buf.String())
	for i, wantUA := range wantUAs {
		var raw map[string]any
		require.NoError(t, json.Unmarshal([]byte(lines[i]), &raw))
		require.Equal(t, wantUA, raw["user_agent"])
		require.Equal(t, wantUA, entries[i].UserAgent)
		require.Equal(t, wantUA, receivedUAs[i])
	}
}
