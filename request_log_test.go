package mixin

import (
	"bufio"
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

func useTempRequestLogFile(t *testing.T) string {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "nested", "requests.jsonl")
	require.NoError(t, UseRequestLogFile(logPath))
	t.Cleanup(func() {
		_ = UseRequestLogFile("")
	})
	return logPath
}

func readLogLines(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer f.Close()

	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	require.NoError(t, sc.Err())
	return lines
}

func readLogEntries(t *testing.T, path string) []requestLogEntry {
	t.Helper()
	lines := readLogLines(t, path)
	entries := make([]requestLogEntry, 0, len(lines))
	for i, line := range lines {
		var e requestLogEntry
		require.NoErrorf(t, json.Unmarshal([]byte(line), &e), "line %d is invalid JSON: %q", i+1, line)
		entries = append(entries, e)
	}
	return entries
}

func TestRequestLog_SuccessAndQueryParams(t *testing.T) {
	setupTestAPIHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		time.Sleep(5 * time.Millisecond)
		_, _ = w.Write([]byte(`{"data":{"ok":true}}`))
	})
	logPath := useTempRequestLogFile(t)

	info, err := os.Stat(logPath)
	require.NoError(t, err)
	require.False(t, info.IsDir())

	client := NewFromAccessToken("token")
	ctx := WithRequestID(context.Background(), "req-success-1")
	var out map[string]bool
	err = client.Get(ctx, "/safe/outputs", map[string]string{
		"limit": "100",
		"state": "unspent",
	}, &out)
	require.NoError(t, err)
	require.True(t, out["ok"])

	lines := readLogLines(t, logPath)
	require.Len(t, lines, 1)
	require.NotContains(t, lines[0], `\u0026`, "query separator & must not be HTML-escaped")

	var raw map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &raw))
	_, hasErrCode := raw["error_code"]
	_, hasErrMsg := raw["error_message"]
	require.False(t, hasErrCode)
	require.False(t, hasErrMsg)

	entries := readLogEntries(t, logPath)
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
	logPath := useTempRequestLogFile(t)

	client := NewFromAccessToken("token")
	ctx := WithRequestID(context.Background(), "req-mixin-err")
	err := client.Post(ctx, "/safe/transactions", map[string]string{"a": "b"}, nil)
	require.Error(t, err)
	require.True(t, IsErrorCodes(err, InsufficientBalance))

	entries := readLogEntries(t, logPath)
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
	logPath := useTempRequestLogFile(t)

	client := NewFromAccessToken("token")
	ctx := WithRequestID(context.Background(), "req-502")
	err := client.Get(ctx, "/me", nil, nil)
	require.Error(t, err)

	lines := readLogLines(t, logPath)
	require.Len(t, lines, 1)
	var raw map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &raw))
	_, hasErrCode := raw["error_code"]
	require.False(t, hasErrCode)

	entries := readLogEntries(t, logPath)
	e := entries[0]
	require.Equal(t, http.StatusBadGateway, e.Status)
	require.Zero(t, e.ErrorCode)
	require.Equal(t, "502 Bad Gateway", e.ErrorMessage)
	require.Equal(t, "req-502", e.RequestID)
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
	logPath := useTempRequestLogFile(t)

	client := NewFromAccessToken("token")

	// 1. X-Request-Id mismatch
	err := client.Get(WithRequestID(context.Background(), "req-mismatch"), "/mismatch", nil, nil)
	require.Error(t, err)

	// 2. Verifier failure
	client.Verifier = failingVerifier{}
	err = client.Get(WithRequestID(context.Background(), "req-verify-fail"), "/verify", nil, nil)
	require.ErrorIs(t, err, ErrResponseVerifyFailed)

	entries := readLogEntries(t, logPath)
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
	logPath := useTempRequestLogFile(t)

	client := NewFromAccessToken("token")
	ctx := WithRequestID(context.Background(), "req-net-err")
	err := client.Post(ctx, "/safe/outputs?limit=5", map[string]int{"x": 1}, nil)
	require.Error(t, err)

	entries := readLogEntries(t, logPath)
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

func TestRequestLog_DisableSwitchAndInvalidPath(t *testing.T) {
	setupTestAPIHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		_, _ = w.Write([]byte(`{"data":{}}`))
	})

	dir := t.TempDir()
	log1 := filepath.Join(dir, "log1.jsonl")
	log2 := filepath.Join(dir, "log2.jsonl")
	t.Cleanup(func() {
		_ = UseRequestLogFile("")
	})

	require.NoError(t, UseRequestLogFile(log1))

	// Invalid path (directory itself) returns error and preserves log1
	require.Error(t, UseRequestLogFile(dir))

	client := NewFromAccessToken("token")
	require.NoError(t, client.Get(WithRequestID(context.Background(), "r1"), "/first", nil, nil))

	// Switch to log2
	require.NoError(t, UseRequestLogFile(log2))
	require.NoError(t, client.Get(WithRequestID(context.Background(), "r2"), "/second", nil, nil))

	// Disable logging
	require.NoError(t, UseRequestLogFile(""))
	require.NoError(t, client.Get(WithRequestID(context.Background(), "r3"), "/third", nil, nil))

	e1 := readLogEntries(t, log1)
	require.Len(t, e1, 1)
	require.Equal(t, "r1", e1[0].RequestID)

	e2 := readLogEntries(t, log2)
	require.Len(t, e2, 1)
	require.Equal(t, "r2", e2[0].RequestID)
}

func TestRequestLog_LogrotateReopen(t *testing.T) {
	setupTestAPIHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		_, _ = w.Write([]byte(`{"data":{}}`))
	})
	logPath := useTempRequestLogFile(t)
	rotatedPath := logPath + ".1"

	client := NewFromAccessToken("token")
	require.NoError(t, client.Get(WithRequestID(context.Background(), "before-rotate"), "/step1", nil, nil))

	// Simulate logrotate rename
	require.NoError(t, os.Rename(logPath, rotatedPath))
	require.NoError(t, client.Get(WithRequestID(context.Background(), "after-rename"), "/step2", nil, nil))

	rotatedEntries := readLogEntries(t, rotatedPath)
	require.Len(t, rotatedEntries, 1)
	require.Equal(t, "before-rotate", rotatedEntries[0].RequestID)

	newEntries := readLogEntries(t, logPath)
	require.Len(t, newEntries, 1)
	require.Equal(t, "after-rename", newEntries[0].RequestID)

	// Simulate file deletion
	require.NoError(t, os.Remove(logPath))
	require.NoError(t, client.Get(WithRequestID(context.Background(), "after-remove"), "/step3", nil, nil))

	recreatedEntries := readLogEntries(t, logPath)
	require.Len(t, recreatedEntries, 1)
	require.Equal(t, "after-remove", recreatedEntries[0].RequestID)
}

func TestRequestLog_MultiProcessConcurrent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		_, _ = w.Write([]byte(`{"data":{"ok":true}}`))
	}))
	defer srv.Close()

	logPath := filepath.Join(t.TempDir(), "shared.jsonl")
	const (
		numProcesses      = 6
		requestsPerWorker = 40
	)

	var wg sync.WaitGroup
	errCh := make(chan error, numProcesses)
	for p := range numProcesses {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestRequestLogHelperProcess$")
			cmd.Env = append(os.Environ(),
				"GO_WANT_HELPER_PROCESS=1",
				"HELPER_API_URL="+srv.URL,
				"MIXIN_SDK_REQUEST_LOG_FILE="+logPath,
				fmt.Sprintf("HELPER_WORKER_ID=%d", workerID),
				fmt.Sprintf("HELPER_REQ_COUNT=%d", requestsPerWorker),
			)
			out, err := cmd.CombinedOutput()
			if err != nil {
				errCh <- fmt.Errorf("worker %d failed: %w\noutput:\n%s", workerID, err, string(out))
			}
		}(p)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		require.NoError(t, err)
	}

	entries := readLogEntries(t, logPath)
	expectedTotal := numProcesses * requestsPerWorker
	require.Len(t, entries, expectedTotal)

	seen := make(map[string]struct{}, expectedTotal)
	for _, e := range entries {
		require.Equal(t, http.StatusOK, e.Status)
		require.Equal(t, http.MethodGet, e.Method)
		require.NotEmpty(t, e.Process)
		require.True(t, filepath.IsAbs(e.Process))
		require.Contains(t, e.Path, "/multi?")
		seen[e.RequestID] = struct{}{}
	}
	require.Len(t, seen, expectedTotal)
}

func TestRequestLogHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}

	httpClient.SetBaseURL(os.Getenv("HELPER_API_URL"))
	workerID := os.Getenv("HELPER_WORKER_ID")
	var count int
	_, err := fmt.Sscanf(os.Getenv("HELPER_REQ_COUNT"), "%d", &count)
	require.NoError(t, err)

	client := NewFromAccessToken("token")
	padding := strings.Repeat("x", 512)

	var wg sync.WaitGroup
	errCh := make(chan error, count)
	for i := range count {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			reqID := fmt.Sprintf("w%s-r%d", workerID, idx)
			ctx := WithRequestID(context.Background(), reqID)
			if err := client.Get(ctx, "/multi", map[string]string{
				"worker": workerID,
				"seq":    fmt.Sprintf("%d", idx),
				"pad":    padding,
			}, nil); err != nil {
				errCh <- err
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		require.NoError(t, err)
	}
}

func TestRequestLog_EnvInitFailureWarnsWithoutPanic(t *testing.T) {
	badPath := t.TempDir() // opening a directory as a log file fails
	cmd := exec.Command(os.Args[0], "-test.run=^TestRequestLogHelperProcess$")
	cmd.Env = append(os.Environ(),
		"MIXIN_SDK_REQUEST_LOG_FILE="+badPath,
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "process must not panic when MIXIN_SDK_REQUEST_LOG_FILE fails")
	require.Contains(t, string(out), "mixin-sdk-go: failed to open request log file")
}

func TestRequestLog_InvalidJSONOnHTTP200(t *testing.T) {
	setupTestAPIHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "oops")
	})
	logPath := useTempRequestLogFile(t)

	client := NewFromAccessToken("token")

	// 1. SDK JSON call (Client.Get) logs decode error on invalid JSON
	err := client.Get(WithRequestID(context.Background(), "req-bad-json"), "/bad", nil, nil)
	require.Error(t, err)

	// 2. Raw Resty call (Client.Request) allows non-JSON HTTP 200 without logging an error
	_, err = client.Request(WithRequestID(context.Background(), "req-raw-text")).Get("/raw")
	require.NoError(t, err)

	entries := readLogEntries(t, logPath)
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

type blockingError struct {
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (e *blockingError) Error() string {
	e.once.Do(func() {
		close(e.entered)
		<-e.release
	})
	return "simulated transport failure"
}

func TestRequestLog_SwitchDuringInFlightEntryDoesNotLoseLog(t *testing.T) {
	dir := t.TempDir()
	log1 := filepath.Join(dir, "log1.jsonl")
	log2 := filepath.Join(dir, "log2.jsonl")
	t.Cleanup(func() { _ = UseRequestLogFile("") })
	require.NoError(t, UseRequestLogFile(log1))

	bErr := &blockingError{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	prevTransport := GetClient().Transport
	GetClient().Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, bErr
	})
	t.Cleanup(func() { GetClient().Transport = prevTransport })

	client := NewFromAccessToken("token")
	done := make(chan error, 1)
	go func() {
		done <- client.Get(WithRequestID(context.Background(), "req-switch"), "/switch", nil, nil)
	}()

	<-bErr.entered
	require.NoError(t, UseRequestLogFile(log2))
	close(bErr.release)
	require.Error(t, <-done)

	e1 := readLogEntries(t, log1)
	e2 := readLogEntries(t, log2)
	require.Equal(t, 1, len(e1)+len(e2), "switching log file must not lose in-flight entry")
	require.Len(t, e2, 1)
	require.Equal(t, "req-switch", e2[0].RequestID)
}
