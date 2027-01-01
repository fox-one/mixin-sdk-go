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
	path      string
	sem       chan struct{}
	done      chan struct{}
	closeOnce sync.Once
	file      *os.File
	closed    bool
}

var (
	errLoggerClosed    = errors.New("request logger closed")
	errFileLockBusy    = errors.New("request log file lock busy")
	errFileLockTimeout = errors.New("request log file lock timeout")

	requestLogLockTimeout = 50 * time.Millisecond

	requestLogger         atomic.Pointer[requestFileLogger]
	requestLoggerSwitchMu sync.Mutex

	processPathOnce sync.Once
	processPathVal  string
)

// UseRequestLogFile writes a JSON Lines log entry for every REST request made
// through the SDK's HTTP client and every Blaze WebSocket handshake to path.
// Multiple processes may safely write to the same file. Pass an empty string to
// disable request logging.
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
		sem:  make(chan struct{}, 1),
		done: make(chan struct{}),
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

	return openAppendFile(path)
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

func writeRequestLogEntry(entry requestLogEntry) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(entry); err != nil {
		return
	}
	line := buf.Bytes()

	const maxSwitchRetries = 3
	for range maxSwitchRetries {
		logger := requestLogger.Load()
		if logger == nil {
			return
		}
		err := logger.writeLine(line)
		if errors.Is(err, errLoggerClosed) {
			continue
		}
		return
	}
}

func (l *requestFileLogger) acquireSem(deadline time.Time) error {
	select {
	case <-l.done:
		return errLoggerClosed
	default:
	}

	select {
	case l.sem <- struct{}{}:
		return nil
	default:
	}

	remaining := time.Until(deadline)
	if remaining <= 0 {
		return errFileLockTimeout
	}

	timer := time.NewTimer(remaining)
	defer timer.Stop()

	select {
	case l.sem <- struct{}{}:
		return nil
	case <-l.done:
		return errLoggerClosed
	case <-timer.C:
		return errFileLockTimeout
	}
}

func lockFileWithDeadline(f *os.File, deadline time.Time, done <-chan struct{}) error {
	err := tryLockFile(f)
	if err == nil {
		return nil
	}
	if !errors.Is(err, errFileLockBusy) {
		return err
	}

	backoff := 200 * time.Microsecond
	const maxBackoff = 2 * time.Millisecond

	timer := time.NewTimer(0)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()

	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return errFileLockTimeout
		}

		wait := min(backoff, remaining)
		timer.Reset(wait)

		select {
		case <-done:
			return errLoggerClosed
		case <-timer.C:
		}

		if backoff < maxBackoff {
			backoff = min(backoff*2, maxBackoff)
		}

		err := tryLockFile(f)
		if err == nil {
			return nil
		}
		if !errors.Is(err, errFileLockBusy) {
			return err
		}
	}
}

func (l *requestFileLogger) writeLine(line []byte) error {
	deadline := time.Now().Add(requestLogLockTimeout)
	if err := l.acquireSem(deadline); err != nil {
		return err
	}
	defer func() { <-l.sem }()

	if l.closed {
		return errLoggerClosed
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

		if err := lockFileWithDeadline(l.file, deadline, l.done); err != nil {
			if !errors.Is(err, errFileLockTimeout) && !errors.Is(err, errLoggerClosed) {
				_ = l.file.Close()
				l.file = nil
			}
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
	l.closeOnce.Do(func() {
		close(l.done)
	})

	l.sem <- struct{}{}
	defer func() { <-l.sem }()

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
	if requestLogger.Load() == nil || resp == nil {
		return
	}

	entry := buildRequestLogEntry(resp.Request, resp)
	mixinErr, unmarshalErr := extractMixinError(resp.Body())
	if mixinErr != nil {
		entry.ErrorCode = mixinErr.Code
		entry.ErrorMessage = mixinErr.Description
	} else if resp.IsError() {
		entry.ErrorMessage = resp.Status()
	} else if resp.Request != nil && expectJSONResponse(resp.Request.Context()) {
		if len(resp.Body()) == 0 {
			entry.ErrorMessage = io.ErrUnexpectedEOF.Error()
		} else if unmarshalErr != nil {
			entry.ErrorMessage = unmarshalErr.Error()
		}
	}

	writeRequestLogEntry(entry)
}

func logRequestError(req *resty.Request, err error) {
	if requestLogger.Load() == nil {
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

	writeRequestLogEntry(entry)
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
	if requestLogger.Load() == nil {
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
		if mixinErr, _ := extractMixinError(body); mixinErr != nil {
			entry.ErrorCode = mixinErr.Code
			entry.ErrorMessage = mixinErr.Description
		} else {
			entry.ErrorMessage = err.Error()
		}
	}

	writeRequestLogEntry(entry)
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

func extractMixinError(body []byte) (*Error, error) {
	if len(body) == 0 {
		return nil, nil
	}
	var payload struct {
		Error *Error `json:"error,omitempty"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	if payload.Error != nil && payload.Error.Code > 0 {
		return payload.Error, nil
	}
	return nil, nil
}
