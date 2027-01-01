package mixin

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-resty/resty/v2"
)

type requestLogEntry struct {
	Time         string `json:"time"`
	Process      string `json:"process"`
	Method       string `json:"method"`
	Path         string `json:"path"`
	RequestID    string `json:"request_id"`
	Status       int    `json:"status"`
	DurationMs   *int64 `json:"duration_ms,omitempty"`
	ErrorCode    int    `json:"error_code,omitempty"`
	ErrorMessage string `json:"error_message,omitempty"`
}

type requestFileLogger struct {
	path   string
	mu     sync.Mutex
	file   *os.File
	closed bool
}

var (
	requestLogger         atomic.Pointer[requestFileLogger]
	requestLoggerSwitchMu sync.Mutex

	processPathOnce sync.Once
	processPathVal  string
)

// UseRequestLogFile writes a JSON Lines log entry for every REST request made
// through the SDK's HTTP client to path. Multiple processes may safely write to
// the same file. Pass an empty string to disable request logging.
func UseRequestLogFile(path string) error {
	requestLoggerSwitchMu.Lock()
	defer requestLoggerSwitchMu.Unlock()

	if path == "" {
		if prev := requestLogger.Swap(nil); prev != nil {
			return prev.close()
		}
		return nil
	}

	if abs, err := filepath.Abs(path); err == nil && abs != "" {
		path = abs
	}

	f, err := openRequestLogFile(path)
	if err != nil {
		return err
	}

	next := &requestFileLogger{
		path: path,
		file: f,
	}

	if prev := requestLogger.Swap(next); prev != nil {
		_ = prev.close()
	}

	return nil
}

func openRequestLogFile(path string) (*os.File, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}

	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
}

func isSameLogFile(path string, f *os.File) (bool, error) {
	pathInfo, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}

	fdInfo, err := f.Stat()
	if err != nil {
		return false, err
	}

	return os.SameFile(pathInfo, fdInfo), nil
}

func (l *requestFileLogger) writeEntry(entry requestLogEntry) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(entry); err != nil {
		return err
	}

	return l.writeLine(buf.Bytes())
}

func (l *requestFileLogger) writeLine(line []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.closed {
		return nil
	}

	const maxReopenAttempts = 3
	for range maxReopenAttempts {
		if l.file == nil {
			f, err := openRequestLogFile(l.path)
			if err != nil {
				return err
			}
			l.file = f
		}

		if err := lockFile(l.file); err != nil {
			_ = l.file.Close()
			l.file = nil
			return err
		}

		same, err := isSameLogFile(l.path, l.file)
		if err != nil || !same {
			_ = unlockFile(l.file)
			_ = l.file.Close()
			l.file = nil
			continue
		}

		_, writeErr := l.file.Write(line)
		_ = unlockFile(l.file)
		if writeErr != nil {
			_ = l.file.Close()
			l.file = nil
		}
		return writeErr
	}

	return errors.New("request log file rotated repeatedly")
}

func (l *requestFileLogger) close() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.closed = true
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}

func currentProcessPath() string {
	processPathOnce.Do(func() {
		if exe, err := os.Executable(); err == nil && exe != "" {
			processPathVal = exe
			return
		}
		if len(os.Args) > 0 && os.Args[0] != "" {
			if abs, err := filepath.Abs(os.Args[0]); err == nil && abs != "" {
				processPathVal = abs
				return
			}
			processPathVal = os.Args[0]
		}
	})
	return processPathVal
}

func logRequestSuccess(resp *resty.Response) {
	logger := requestLogger.Load()
	if logger == nil || resp == nil {
		return
	}

	entry := buildRequestLogEntry(resp.Request, resp)
	if mixinErr := extractMixinError(resp.Body()); mixinErr != nil {
		entry.ErrorCode = mixinErr.Code
		entry.ErrorMessage = mixinErr.Description
	} else if resp.IsError() {
		entry.ErrorMessage = resp.Status()
	}

	_ = logger.writeEntry(entry)
}

func logRequestError(req *resty.Request, err error) {
	logger := requestLogger.Load()
	if logger == nil {
		return
	}

	var resp *resty.Response
	cause := err
	var respErr *resty.ResponseError
	if errors.As(err, &respErr) {
		resp = respErr.Response
		if respErr.Err != nil {
			cause = respErr.Err
		}
	}

	if req == nil && resp != nil {
		req = resp.Request
	}

	entry := buildRequestLogEntry(req, resp)
	if cause != nil {
		entry.ErrorMessage = cause.Error()
	}

	_ = logger.writeEntry(entry)
}

func buildRequestLogEntry(req *resty.Request, resp *resty.Response) requestLogEntry {
	ts := time.Now().UTC()
	if resp != nil && !resp.ReceivedAt().IsZero() {
		ts = resp.ReceivedAt().UTC()
	}

	var status int
	if resp != nil && resp.RawResponse != nil {
		status = resp.StatusCode()
	}

	var duration time.Duration
	if resp != nil && !resp.ReceivedAt().IsZero() && resp.Request != nil && !resp.Request.Time.IsZero() {
		duration = resp.Time()
	} else if req != nil && !req.Time.IsZero() {
		duration = time.Since(req.Time)
	}
	if duration < 0 {
		duration = 0
	}
	durationMs := duration.Milliseconds()

	return requestLogEntry{
		Time:       ts.Format(time.RFC3339Nano),
		Process:    currentProcessPath(),
		Method:     extractRequestMethod(req),
		Path:       extractRequestPath(req),
		RequestID:  extractRequestIDFromRequest(req),
		Status:     status,
		DurationMs: &durationMs,
	}
}

func logBlazeConnect(targetURL, requestID string, resp *http.Response, err error) {
	logger := requestLogger.Load()
	if logger == nil {
		return
	}

	var status int
	var body []byte
	if resp != nil {
		status = resp.StatusCode
		if err != nil && resp.Body != nil {
			body, _ = io.ReadAll(resp.Body)
		}
	}

	entry := requestLogEntry{
		Time:      time.Now().UTC().Format(time.RFC3339Nano),
		Process:   currentProcessPath(),
		Method:    "WS",
		Path:      targetURL,
		RequestID: requestID,
		Status:    status,
	}

	if err != nil {
		if mixinErr := extractMixinError(body); mixinErr != nil {
			entry.ErrorCode = mixinErr.Code
			entry.ErrorMessage = mixinErr.Description
		} else {
			entry.ErrorMessage = err.Error()
		}
	}

	_ = logger.writeEntry(entry)
}

func extractRequestMethod(req *resty.Request) string {
	if req == nil {
		return ""
	}
	if req.RawRequest != nil && req.RawRequest.Method != "" {
		return req.RawRequest.Method
	}
	return req.Method
}

func extractRequestPath(req *resty.Request) string {
	if req == nil {
		return ""
	}
	if req.RawRequest != nil && req.RawRequest.URL != nil {
		return req.RawRequest.URL.RequestURI()
	}
	if req.URL == "" {
		return ""
	}
	u, err := url.Parse(req.URL)
	if err != nil {
		return req.URL
	}
	if len(req.QueryParam) > 0 {
		q := u.Query()
		for k, vals := range req.QueryParam {
			for _, v := range vals {
				q.Add(k, v)
			}
		}
		u.RawQuery = q.Encode()
	}
	return u.RequestURI()
}

func extractRequestIDFromRequest(req *resty.Request) string {
	if req == nil {
		return ""
	}
	if id := req.Header.Get(xRequestID); id != "" {
		return id
	}
	if req.RawRequest != nil {
		if id := req.RawRequest.Header.Get(xRequestID); id != "" {
			return id
		}
	}
	if id, ok := req.Context().Value(requestIdKey).(string); ok {
		return id
	}
	return ""
}

func extractMixinError(body []byte) *Error {
	if len(body) == 0 {
		return nil
	}
	var payload struct {
		Error *Error `json:"error,omitempty"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil
	}
	if payload.Error != nil && payload.Error.Code > 0 {
		return payload.Error
	}
	return nil
}
