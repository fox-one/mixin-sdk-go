package mixin

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-resty/resty/v2"
)

// RequestLogLevel controls which SDK requests are logged.
type RequestLogLevel int32

const (
	// RequestLogOff disables request logging (default).
	RequestLogOff RequestLogLevel = iota
	// RequestLogError logs only failed REST requests (including HTTP 200
	// responses with a Mixin error body) and failed Blaze WebSocket handshakes.
	RequestLogError
	// RequestLogAll logs all REST requests and Blaze WebSocket handshakes.
	RequestLogAll
)

type requestLogEntry struct {
	Time              string `json:"time"`
	Method            string `json:"method"`
	Path              string `json:"path"`
	RequestID         string `json:"request_id"`
	UserAgent         string `json:"user_agent,omitempty"`
	Status            int    `json:"status"`
	DurationMs        *int64 `json:"duration_ms,omitempty"`
	MixinErrorCode    int    `json:"mixin_error_code,omitempty"`
	MixinErrorMessage string `json:"mixin_error_message,omitempty"`
}

var (
	requestLogLevel  atomic.Int32
	requestLogMu     sync.Mutex
	requestLogWriter io.Writer = os.Stderr
)

// UseRequestLog configures JSON Lines request logging for REST requests made
// through the SDK's HTTP client and Blaze WebSocket handshakes.
// Logging is disabled (RequestLogOff) by default. When enabled without a writer,
// logs are written to os.Stderr. Passing one or more writers directs output to them.
func UseRequestLog(level RequestLogLevel, writers ...io.Writer) {
	requestLogMu.Lock()
	defer requestLogMu.Unlock()

	if level <= RequestLogOff {
		requestLogLevel.Store(int32(RequestLogOff))
		requestLogWriter = os.Stderr
		return
	}
	if level >= RequestLogAll {
		level = RequestLogAll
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
	requestLogLevel.Store(int32(level))
}

func parseRequestLogLevel(raw string) (RequestLogLevel, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "0", "off", "none":
		return RequestLogOff, true
	case "1", "error":
		return RequestLogError, true
	case "2", "all":
		return RequestLogAll, true
	default:
		return RequestLogOff, false
	}
}

func currentRequestLogLevel() RequestLogLevel {
	return RequestLogLevel(requestLogLevel.Load())
}

func writeRequestLogEntry(entry requestLogEntry, isError bool) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(entry); err != nil {
		return
	}

	requestLogMu.Lock()
	defer requestLogMu.Unlock()
	level := currentRequestLogLevel()
	if level == RequestLogOff || (!isError && level < RequestLogAll) || requestLogWriter == nil {
		return
	}
	_, _ = requestLogWriter.Write(buf.Bytes())
}

func logRequestSuccess(resp *resty.Response) {
	level := currentRequestLogLevel()
	if level == RequestLogOff || resp == nil {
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
	case unmarshalErr != nil:
		errorMessage = unmarshalErr.Error()
	}

	isError := errorCode != 0 || errorMessage != ""
	if !isError && level < RequestLogAll {
		return
	}

	entry := buildRequestLogEntry(resp.Request, resp)
	entry.MixinErrorCode = errorCode
	entry.MixinErrorMessage = errorMessage
	writeRequestLogEntry(entry, isError)
}

func logRequestError(req *resty.Request, err error) {
	if currentRequestLogLevel() == RequestLogOff {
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
		entry.MixinErrorMessage = cause.Error()
	}

	writeRequestLogEntry(entry, true)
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
		Method:     extractRequestMethod(req),
		Path:       extractRequestPath(req),
		RequestID:  extractRequestIDFromRequest(req),
		UserAgent:  extractRequestUserAgent(req),
		Status:     status,
		DurationMs: &durationMs,
	}
}

func logBlazeConnect(targetURL, requestID, userAgent string, resp *http.Response, err error) {
	level := currentRequestLogLevel()
	if level == RequestLogOff || (err == nil && level < RequestLogAll) {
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
		Method:    "WS",
		Path:      targetURL,
		RequestID: requestID,
		UserAgent: userAgent,
		Status:    status,
	}

	if err != nil {
		if mixinErr, _ := extractMixinError(body); mixinErr != nil {
			entry.MixinErrorCode = mixinErr.Code
			entry.MixinErrorMessage = mixinErr.Description
		} else {
			entry.MixinErrorMessage = err.Error()
		}
	}

	writeRequestLogEntry(entry, err != nil)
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

func extractRequestUserAgent(req *resty.Request) string {
	if req == nil {
		return ""
	}
	if req.RawRequest != nil {
		if ua := req.RawRequest.Header.Get("User-Agent"); ua != "" {
			return ua
		}
	}
	return req.Header.Get("User-Agent")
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
