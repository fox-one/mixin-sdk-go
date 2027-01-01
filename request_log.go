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

var (
	requestLogEnabled atomic.Bool
	requestLogMu      sync.Mutex
	requestLogWriter  io.Writer = os.Stderr

	processPathOnce sync.Once
	processPathVal  string
)

// UseRequestLog enables or disables writing JSON Lines logs for failed REST
// requests made through the SDK's HTTP client (including HTTP 200 responses
// containing a Mixin error body) and failed Blaze WebSocket handshakes.
// Request logging is disabled by default. When enabled without a writer, logs
// are written to os.Stderr. Passing one or more writers directs output to them.
func UseRequestLog(enabled bool, writers ...io.Writer) {
	requestLogMu.Lock()
	defer requestLogMu.Unlock()

	if !enabled {
		requestLogEnabled.Store(false)
		requestLogWriter = os.Stderr
		return
	}

	var valid []io.Writer
	for _, w := range writers {
		if w != nil {
			valid = append(valid, w)
		}
	}
	switch len(valid) {
	case 0:
		requestLogWriter = os.Stderr
	case 1:
		requestLogWriter = valid[0]
	default:
		requestLogWriter = io.MultiWriter(valid...)
	}
	requestLogEnabled.Store(true)
}

func writeRequestLogEntry(entry requestLogEntry) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(entry); err != nil {
		return
	}

	requestLogMu.Lock()
	defer requestLogMu.Unlock()
	if !requestLogEnabled.Load() || requestLogWriter == nil {
		return
	}
	_, _ = requestLogWriter.Write(buf.Bytes())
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
	if !requestLogEnabled.Load() || resp == nil {
		return
	}

	var (
		errorCode    int
		errorMessage string
	)
	mixinErr, unmarshalErr := extractMixinError(resp.Body())
	switch {
	case mixinErr != nil:
		errorCode = mixinErr.Code
		errorMessage = mixinErr.Description
	case resp.IsError():
		errorMessage = resp.Status()
	case resp.Request != nil && expectJSONResponse(resp.Request.Context()) && len(resp.Body()) == 0:
		errorMessage = io.ErrUnexpectedEOF.Error()
	case resp.Request != nil && expectJSONResponse(resp.Request.Context()) && unmarshalErr != nil:
		errorMessage = unmarshalErr.Error()
	default:
		return
	}

	entry := buildRequestLogEntry(resp.Request, resp)
	entry.ErrorCode = errorCode
	entry.ErrorMessage = errorMessage
	writeRequestLogEntry(entry)
}

func logRequestError(req *resty.Request, err error) {
	if !requestLogEnabled.Load() {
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
	if !requestLogEnabled.Load() || err == nil {
		return
	}

	var status int
	var body []byte
	if resp != nil {
		status = resp.StatusCode
		if resp.Body != nil {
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

	if mixinErr, _ := extractMixinError(body); mixinErr != nil {
		entry.ErrorCode = mixinErr.Code
		entry.ErrorMessage = mixinErr.Description
	} else {
		entry.ErrorMessage = err.Error()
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
