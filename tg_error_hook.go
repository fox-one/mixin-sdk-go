package mixin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-resty/resty/v2"
)

const (
	envTelegramBotToken = "MIXIN_SDK_TG_BOT_TOKEN"
	envTelegramChatID   = "MIXIN_SDK_TG_CHAT_ID"

	defaultTelegramAPIBase = "https://api.telegram.org"
	tgErrorQueueSize       = 64
	tgSendTimeout          = 5 * time.Second
	tgRateLimitInterval    = time.Second
	tgMaxMessageRunes      = 4096
	tgMaxRequestBodyRunes  = 1200
	tgMaxErrorExtraRunes   = 800
	tgMaxFieldRunes        = 512
	tgRedactedValue        = "[REDACTED]"
)

var sensitiveJSONKeys = map[string]struct{}{
	"pin":                 {},
	"old_pin":             {},
	"new_pin":             {},
	"pin_base64":          {},
	"old_pin_base64":      {},
	"pin_token":           {},
	"pin_token_base64":    {},
	"client_secret":       {},
	"app_secret":          {},
	"session_secret":      {},
	"secret":              {},
	"code":                {},
	"code_verifier":       {},
	"private_key":         {},
	"session_private_key": {},
	"spend_key":           {},
	"private_spend_key":   {},
	"private_view_key":    {},
	"access_token":        {},
	"refresh_token":       {},
	"token":               {},
	"password":            {},
	"authorization":       {},
}

func init() {
	registerTelegramErrorHookFromEnv(httpClient)
}

func registerTelegramErrorHookFromEnv(client *resty.Client) *telegramErrorNotifier {
	token := strings.TrimSpace(os.Getenv(envTelegramBotToken))
	chatID := strings.TrimSpace(os.Getenv(envTelegramChatID))
	if token == "" || chatID == "" {
		return nil
	}

	notifier := newTelegramErrorNotifier(telegramErrorConfig{
		token:       token,
		chatID:      chatID,
		apiBase:     defaultTelegramAPIBase,
		queueSize:   tgErrorQueueSize,
		minInterval: tgRateLimitInterval,
		httpClient:  &http.Client{Timeout: tgSendTimeout},
	})
	client.OnAfterResponse(notifier.afterResponseHook)
	return notifier
}

type telegramErrorConfig struct {
	token       string
	chatID      string
	apiBase     string
	processName string
	hostname    string
	queueSize   int
	minInterval time.Duration
	httpClient  *http.Client
}

type telegramErrorNotifier struct {
	endpoint    string
	chatID      string
	processName string
	hostname    string
	minInterval time.Duration
	httpClient  *http.Client

	queue    chan string
	ctx      context.Context
	cancel   context.CancelFunc
	stopped  chan struct{}
	stopOnce sync.Once
}

func newTelegramErrorNotifier(cfg telegramErrorConfig) *telegramErrorNotifier {
	apiBase := strings.TrimRight(cfg.apiBase, "/")
	if apiBase == "" {
		apiBase = defaultTelegramAPIBase
	}

	queueSize := cfg.queueSize
	if queueSize <= 0 {
		queueSize = tgErrorQueueSize
	}

	client := cfg.httpClient
	if client == nil {
		client = &http.Client{Timeout: tgSendTimeout}
	}

	processName := cfg.processName
	if processName == "" {
		processName = currentProcessName()
	}

	hostname := cfg.hostname
	if hostname == "" {
		hostname = currentHostname()
	}

	ctx, cancel := context.WithCancel(context.Background())
	n := &telegramErrorNotifier{
		endpoint:    fmt.Sprintf("%s/bot%s/sendMessage", apiBase, cfg.token),
		chatID:      cfg.chatID,
		processName: processName,
		hostname:    hostname,
		minInterval: cfg.minInterval,
		httpClient:  client,
		queue:       make(chan string, queueSize),
		ctx:         ctx,
		cancel:      cancel,
		stopped:     make(chan struct{}),
	}

	go n.run()
	return n
}

func (n *telegramErrorNotifier) stop() {
	n.stopOnce.Do(func() {
		n.cancel()
	})
	<-n.stopped
}

func (n *telegramErrorNotifier) afterResponseHook(_ *resty.Client, r *resty.Response) error {
	if r == nil || r.StatusCode() != http.StatusOK {
		return nil
	}

	mixinErr := parseMixinError(r.Body())
	if mixinErr == nil {
		return nil
	}

	msg := formatTelegramErrorMessage(r, mixinErr, n.processName, n.hostname)
	n.enqueue(msg)
	return nil
}

func (n *telegramErrorNotifier) enqueue(msg string) {
	select {
	case <-n.ctx.Done():
		return
	default:
	}

	select {
	case n.queue <- msg:
	default:
	}
}

func (n *telegramErrorNotifier) run() {
	defer close(n.stopped)

	var lastSent time.Time
	for {
		select {
		case <-n.ctx.Done():
			return
		case msg := <-n.queue:
			if n.minInterval > 0 && !lastSent.IsZero() {
				if wait := n.minInterval - time.Since(lastSent); wait > 0 {
					timer := time.NewTimer(wait)
					select {
					case <-n.ctx.Done():
						timer.Stop()
						return
					case <-timer.C:
					}
				}
			}

			n.send(msg)
			lastSent = time.Now()
		}
	}
}

type telegramSendMessagePayload struct {
	ChatID                string `json:"chat_id"`
	Text                  string `json:"text"`
	ParseMode             string `json:"parse_mode"`
	DisableWebPagePreview bool   `json:"disable_web_page_preview"`
}

func (n *telegramErrorNotifier) send(text string) {
	payload, err := json.Marshal(telegramSendMessagePayload{
		ChatID:                n.chatID,
		Text:                  text,
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
	})
	if err != nil {
		return
	}

	ctx, cancel := context.WithTimeout(n.ctx, tgSendTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.endpoint, bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := n.httpClient.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
}

func parseMixinError(raw []byte) *Error {
	if len(raw) == 0 || !bytes.Contains(raw, []byte(`"error"`)) {
		return nil
	}

	var body struct {
		Error *Error `json:"error,omitempty"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil
	}
	if body.Error == nil || body.Error.Code <= 0 {
		return nil
	}
	return body.Error
}

func currentProcessName() string {
	if len(os.Args) > 0 && os.Args[0] != "" {
		return filepath.Base(os.Args[0])
	}
	return "unknown"
}

func currentHostname() string {
	if h, err := os.Hostname(); err == nil && h != "" {
		return h
	}
	return "unknown"
}

type tgErrorMessageFields struct {
	processName string
	hostname    string
	method      string
	requestURL  string
	requestID   string
	duration    string
	errSummary  string
	errExtra    string
	requestBody string
}

func formatTelegramErrorMessage(r *resty.Response, mixinErr *Error, processName, hostname string) string {
	method, reqURL := extractRequestMethodAndURL(r)
	requestID := extractTelegramRequestID(r)

	duration := r.Time()
	if duration >= time.Millisecond {
		duration = duration.Round(time.Millisecond)
	}

	fields := tgErrorMessageFields{
		processName: truncateRunes(processName, 128),
		hostname:    truncateRunes(hostname, 128),
		method:      method,
		requestURL:  truncateRunes(redactURL(reqURL), tgMaxFieldRunes),
		requestID:   truncateRunes(requestID, 128),
		duration:    duration.String(),
		errSummary:  fmt.Sprintf("[%d/%d] %s", mixinErr.Status, mixinErr.Code, truncateRunes(mixinErr.Description, tgMaxFieldRunes)),
		errExtra:    formatErrorExtra(mixinErr.Extra, tgMaxErrorExtraRunes),
		requestBody: formatRequestBody(r.Request, tgMaxRequestBodyRunes),
	}

	msg := renderTelegramErrorHTML(fields)
	if utf8.RuneCountInString(msg) <= tgMaxMessageRunes {
		return msg
	}

	// HTML escaping can expand quotes/brackets significantly; shrink optional blocks first.
	for _, limit := range []int{400, 120, 0} {
		fields.requestBody = truncateRunes(fields.requestBody, limit)
		msg = renderTelegramErrorHTML(fields)
		if utf8.RuneCountInString(msg) <= tgMaxMessageRunes {
			return msg
		}

		fields.errExtra = truncateRunes(fields.errExtra, limit)
		msg = renderTelegramErrorHTML(fields)
		if utf8.RuneCountInString(msg) <= tgMaxMessageRunes {
			return msg
		}
	}

	// Final fallback: shrink URL and error summary to guarantee valid HTML within 4096 runes.
	fields.requestURL = truncateRunes(fields.requestURL, 160)
	fields.errSummary = truncateRunes(fields.errSummary, 160)
	fields.requestBody = ""
	fields.errExtra = ""
	msg = renderTelegramErrorHTML(fields)
	if utf8.RuneCountInString(msg) <= tgMaxMessageRunes {
		return msg
	}

	plain := fmt.Sprintf("Mixin API Error (HTTP 200) | %s@%s | %s %s | %s",
		fields.processName, fields.hostname, fields.method, fields.requestURL, fields.errSummary)
	return html.EscapeString(truncateRunes(plain, tgMaxMessageRunes/5))
}

func renderTelegramErrorHTML(f tgErrorMessageFields) string {
	var b strings.Builder
	b.WriteString("<b>Mixin API Error (HTTP 200)</b>\n")
	fmt.Fprintf(&b, "<b>Process:</b> <code>%s</code>\n", html.EscapeString(f.processName))
	fmt.Fprintf(&b, "<b>Host:</b> <code>%s</code>\n", html.EscapeString(f.hostname))
	fmt.Fprintf(&b, "<b>Request:</b> <code>%s %s</code>\n", html.EscapeString(f.method), html.EscapeString(f.requestURL))
	if f.requestID != "" {
		fmt.Fprintf(&b, "<b>Request-ID:</b> <code>%s</code>\n", html.EscapeString(f.requestID))
	}
	fmt.Fprintf(&b, "<b>Duration:</b> <code>%s</code>\n", html.EscapeString(f.duration))
	fmt.Fprintf(&b, "<b>Error:</b> <code>%s</code>", html.EscapeString(f.errSummary))

	if f.errExtra != "" {
		fmt.Fprintf(&b, "\n<b>Extra:</b>\n<pre>%s</pre>", html.EscapeString(f.errExtra))
	}
	if f.requestBody != "" {
		fmt.Fprintf(&b, "\n<b>Request Body:</b>\n<pre>%s</pre>", html.EscapeString(f.requestBody))
	}

	return b.String()
}

func extractTelegramRequestID(r *resty.Response) string {
	if r == nil {
		return ""
	}
	if r.Request != nil {
		if id := r.Request.Header.Get(xRequestID); id != "" {
			return id
		}
		if r.Request.RawRequest != nil {
			if id := r.Request.RawRequest.Header.Get(xRequestID); id != "" {
				return id
			}
		}
	}
	return r.Header().Get(xRequestID)
}

func extractRequestMethodAndURL(r *resty.Response) (method, reqURL string) {
	if r == nil || r.Request == nil {
		return "", ""
	}

	if r.Request.RawRequest != nil {
		method = r.Request.RawRequest.Method
		if r.Request.RawRequest.URL != nil {
			reqURL = r.Request.RawRequest.URL.String()
		}
	}
	if method == "" {
		method = r.Request.Method
	}
	if reqURL == "" {
		reqURL = r.Request.URL
	}
	return method, reqURL
}

func redactURL(rawURL string) string {
	if rawURL == "" || !strings.Contains(rawURL, "?") {
		return rawURL
	}

	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}

	q := u.Query()
	changed := false
	for k := range q {
		if isSensitiveKey(k) {
			q.Set(k, tgRedactedValue)
			changed = true
		}
	}
	if !changed {
		return rawURL
	}

	u.RawQuery = q.Encode()
	return u.String()
}

func formatErrorExtra(extra map[string]any, maxRunes int) string {
	if len(extra) == 0 || maxRunes <= 0 {
		return ""
	}

	redacted := redactValue(extra)
	data, err := json.MarshalIndent(redacted, "", "  ")
	if err != nil {
		return ""
	}
	return truncateRunes(string(data), maxRunes)
}

func formatRequestBody(req *resty.Request, maxRunes int) string {
	if req == nil || req.Body == nil || maxRunes <= 0 {
		return ""
	}

	var raw []byte
	switch v := req.Body.(type) {
	case []byte:
		raw = v
	case string:
		raw = []byte(v)
	case io.Reader:
		return "[stream]"
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return truncateRunes(fmt.Sprintf("%v", v), maxRunes)
		}
		raw = b
	}

	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}

	if redacted, ok := redactJSONBytes(raw); ok {
		return truncateRunes(redacted, maxRunes)
	}

	return truncateRunes(string(raw), maxRunes)
}

func redactJSONBytes(raw []byte) (string, bool) {
	if len(raw) == 0 || (raw[0] != '{' && raw[0] != '[') {
		return "", false
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	var decoded any
	if err := dec.Decode(&decoded); err != nil {
		return "", false
	}

	redacted := redactValue(decoded)
	out, err := json.MarshalIndent(redacted, "", "  ")
	if err != nil {
		return "", false
	}
	return string(out), true
}

func redactValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if isSensitiveKey(k) {
				out[k] = tgRedactedValue
			} else {
				out[k] = redactValue(item)
			}
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = redactValue(item)
		}
		return out
	default:
		return v
	}
}

func isSensitiveKey(key string) bool {
	_, ok := sensitiveJSONKeys[strings.ToLower(strings.TrimSpace(key))]
	return ok
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}

	const ellipsis = "...(truncated)"
	ellipsisRunes := utf8.RuneCountInString(ellipsis)
	if maxRunes <= ellipsisRunes {
		return string([]rune(s)[:maxRunes])
	}

	runes := []rune(s)
	return string(runes[:maxRunes-ellipsisRunes]) + ellipsis
}
