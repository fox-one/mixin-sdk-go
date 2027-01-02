//go:build !js

package mixin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

func TestRequestLog_BlazeConnectErrorLevel(t *testing.T) {
	buf := captureRequestLog(t, RequestLogError)
	oldBlazeURL := blazeURL
	t.Cleanup(func() { UseBlazeURL(oldBlazeURL) })

	client := NewFromAccessToken("token")

	// 1. Successful WebSocket handshake (must NOT be logged under RequestLogError)
	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"Mixin-Blaze-1"}})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		_, _, _ = conn.Read(r.Context())
	}))
	defer wsSrv.Close()
	wsURL := "ws" + strings.TrimPrefix(wsSrv.URL, "http")
	UseBlazeURL(wsURL)

	conn, err := connectMixinBlaze(WithRequestID(context.Background(), "blaze-ok"), client, func() {})
	require.NoError(t, err)
	_ = conn.CloseNow()
	require.Empty(t, buf.String(), "successful WS handshake must not be logged under RequestLogError")

	// 2. Handshake rejected with Mixin JSON error (401)
	errJSONSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"status":401,"code":401,"description":"Unauthorized."}}`))
	}))
	defer errJSONSrv.Close()
	errJSONURL := "ws" + strings.TrimPrefix(errJSONSrv.URL, "http")
	UseBlazeURL(errJSONURL)

	_, err = connectMixinBlaze(WithRequestID(context.Background(), "blaze-401"), client, func() {})
	require.Error(t, err)

	// 3. Handshake rejected with non-JSON 502
	errHTMLSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`<html>Bad Gateway</html>`))
	}))
	defer errHTMLSrv.Close()
	errHTMLURL := "ws" + strings.TrimPrefix(errHTMLSrv.URL, "http")
	UseBlazeURL(errHTMLURL)

	_, err = connectMixinBlaze(WithRequestID(context.Background(), "blaze-502"), client, func() {})
	require.Error(t, err)

	// 4. Network dial failure (closed server)
	closedSrv := httptest.NewServer(http.NotFoundHandler())
	closedURL := "ws" + strings.TrimPrefix(closedSrv.URL, "http")
	closedSrv.Close()
	UseBlazeURL(closedURL)

	_, err = connectMixinBlaze(WithRequestID(context.Background(), "blaze-net-err"), client, func() {})
	require.Error(t, err)

	lines := parseLogLines(t, buf.String())
	require.Len(t, lines, 3)

	// Ensure duration_ms is omitted on all WS entries
	for i, line := range lines {
		var raw map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &raw))
		_, hasDuration := raw["duration_ms"]
		require.Falsef(t, hasDuration, "WS log line %d should omit duration_ms: %s", i+1, line)
	}

	entries := parseLogEntries(t, buf.String())
	wantUA := httpClient.Header.Get("User-Agent")

	// Entry 1: Mixin 401 JSON error
	require.Equal(t, "WS", entries[0].Method)
	require.Equal(t, errJSONURL, entries[0].Path)
	require.Equal(t, "blaze-401", entries[0].RequestID)
	require.Equal(t, wantUA, entries[0].UserAgent)
	require.Equal(t, http.StatusUnauthorized, entries[0].Status)
	require.Equal(t, Unauthorized, entries[0].MixinErrorCode)
	require.Equal(t, "Unauthorized.", entries[0].MixinErrorMessage)

	// Entry 2: non-JSON 502 error
	require.Equal(t, "WS", entries[1].Method)
	require.Equal(t, errHTMLURL, entries[1].Path)
	require.Equal(t, "blaze-502", entries[1].RequestID)
	require.Equal(t, wantUA, entries[1].UserAgent)
	require.Equal(t, http.StatusBadGateway, entries[1].Status)
	require.Zero(t, entries[1].MixinErrorCode)
	require.NotEmpty(t, entries[1].MixinErrorMessage)

	// Entry 3: transport error
	require.Equal(t, "WS", entries[2].Method)
	require.Equal(t, closedURL, entries[2].Path)
	require.Equal(t, "blaze-net-err", entries[2].RequestID)
	require.Equal(t, wantUA, entries[2].UserAgent)
	require.Zero(t, entries[2].Status)
	require.Zero(t, entries[2].MixinErrorCode)
	require.NotEmpty(t, entries[2].MixinErrorMessage)
}

func TestRequestLog_BlazeConnectAllLevel(t *testing.T) {
	buf := captureRequestLog(t, RequestLogAll)
	oldBlazeURL := blazeURL
	t.Cleanup(func() { UseBlazeURL(oldBlazeURL) })

	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"Mixin-Blaze-1"}})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		_, _, _ = conn.Read(r.Context())
	}))
	defer wsSrv.Close()
	wsURL := "ws" + strings.TrimPrefix(wsSrv.URL, "http")
	UseBlazeURL(wsURL)

	client := NewFromAccessToken("token")
	conn, err := connectMixinBlaze(WithRequestID(context.Background(), "blaze-all-ok"), client, func() {})
	require.NoError(t, err)
	_ = conn.CloseNow()

	lines := parseLogLines(t, buf.String())
	require.Len(t, lines, 1)
	var raw map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &raw))
	_, hasDuration := raw["duration_ms"]
	require.False(t, hasDuration)

	entries := parseLogEntries(t, buf.String())
	require.Equal(t, "WS", entries[0].Method)
	require.Equal(t, wsURL, entries[0].Path)
	require.Equal(t, "blaze-all-ok", entries[0].RequestID)
	require.Equal(t, httpClient.Header.Get("User-Agent"), entries[0].UserAgent)
	require.NotEmpty(t, entries[0].UserAgent)
	require.Equal(t, http.StatusSwitchingProtocols, entries[0].Status)
	require.Nil(t, entries[0].DurationMs)
	require.Zero(t, entries[0].MixinErrorCode)
	require.Empty(t, entries[0].MixinErrorMessage)
}

func TestRequestLog_BlazeURLSwitchDuringHandshake(t *testing.T) {
	buf := captureRequestLog(t, RequestLogError)
	oldBlazeURL := blazeURL
	t.Cleanup(func() { UseBlazeURL(oldBlazeURL) })

	UseBlazeURL("wss://a.invalid")
	client := NewFromAccessToken("token")

	_, err := connectMixinBlaze(
		WithRequestID(context.Background(), "blaze-route-switch"),
		client,
		func() {},
		func(opts *websocket.DialOptions) {
			opts.HTTPClient = &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					UseBlazeURL("wss://b.invalid")
					return &http.Response{
						StatusCode: http.StatusBadGateway,
						Status:     "502 Bad Gateway",
						Header:     make(http.Header),
						Body:       http.NoBody,
						Request:    r,
					}, nil
				}),
			}
		},
	)
	require.Error(t, err)

	entries := parseLogEntries(t, buf.String())
	require.Len(t, entries, 1)
	require.Equal(t, "WS", entries[0].Method)
	require.Equal(t, "wss://a.invalid", entries[0].Path)
	require.Equal(t, "blaze-route-switch", entries[0].RequestID)
	require.Equal(t, httpClient.Header.Get("User-Agent"), entries[0].UserAgent)
	require.Equal(t, http.StatusBadGateway, entries[0].Status)
	require.Nil(t, entries[0].DurationMs)
}

func TestRequestLog_BlazeUserAgent(t *testing.T) {
	buf := captureRequestLog(t, RequestLogAll)
	oldBlazeURL := blazeURL
	oldAgent := httpClient.Header.Get("User-Agent")
	t.Cleanup(func() {
		UseBlazeURL(oldBlazeURL)
		httpClient.SetHeader("User-Agent", oldAgent)
	})

	var receivedUAs []string
	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedUAs = append(receivedUAs, r.Header.Get("User-Agent"))
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"Mixin-Blaze-1"}})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		_, _, _ = conn.Read(r.Context())
	}))
	defer wsSrv.Close()
	UseBlazeURL("ws" + strings.TrimPrefix(wsSrv.URL, "http"))

	client := NewFromAccessToken("token")

	// 1. Default UA
	conn, err := connectMixinBlaze(WithRequestID(context.Background(), "blaze-ua-default"), client, func() {})
	require.NoError(t, err)
	_ = conn.CloseNow()

	// 2. Global override via UseUserAgent
	UseUserAgent("CustomBlazeGlobal/1.0")
	conn, err = connectMixinBlaze(WithRequestID(context.Background(), "blaze-ua-global"), client, func() {})
	require.NoError(t, err)
	_ = conn.CloseNow()

	// 3. Per-handshake override via BlazeOption
	conn, err = connectMixinBlaze(WithRequestID(context.Background(), "blaze-ua-opt"), client, func() {}, func(opts *websocket.DialOptions) {
		opts.HTTPHeader.Set("User-Agent", "CustomBlazeOpt/2.0")
	})
	require.NoError(t, err)
	_ = conn.CloseNow()

	lines := parseLogLines(t, buf.String())
	require.Len(t, lines, 3)
	require.Len(t, receivedUAs, 3)

	wantUAs := []string{oldAgent, "CustomBlazeGlobal/1.0", "CustomBlazeOpt/2.0"}
	entries := parseLogEntries(t, buf.String())
	for i, wantUA := range wantUAs {
		var raw map[string]any
		require.NoError(t, json.Unmarshal([]byte(lines[i]), &raw))
		require.Equal(t, wantUA, raw["user_agent"])
		require.Equal(t, wantUA, entries[i].UserAgent)
		require.Equal(t, wantUA, receivedUAs[i])
	}
}
