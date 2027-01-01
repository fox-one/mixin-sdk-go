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

func TestRequestLog_BlazeConnect(t *testing.T) {
	buf := captureRequestLog(t)
	oldBlazeURL := blazeURL
	t.Cleanup(func() { UseBlazeURL(oldBlazeURL) })

	client := NewFromAccessToken("token")

	// 1. Successful WebSocket handshake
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
	require.Len(t, lines, 4)

	// Ensure duration_ms is omitted on all WS entries
	for i, line := range lines {
		var raw map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &raw))
		_, hasDuration := raw["duration_ms"]
		require.Falsef(t, hasDuration, "WS log line %d should omit duration_ms: %s", i+1, line)
	}

	entries := parseLogEntries(t, buf.String())

	// Entry 1: success
	require.Equal(t, "WS", entries[0].Method)
	require.Equal(t, wsURL, entries[0].Path)
	require.Equal(t, "blaze-ok", entries[0].RequestID)
	require.Equal(t, http.StatusSwitchingProtocols, entries[0].Status)
	require.Nil(t, entries[0].DurationMs)
	require.Zero(t, entries[0].ErrorCode)
	require.Empty(t, entries[0].ErrorMessage)

	// Entry 2: Mixin 401 JSON error
	require.Equal(t, "WS", entries[1].Method)
	require.Equal(t, errJSONURL, entries[1].Path)
	require.Equal(t, "blaze-401", entries[1].RequestID)
	require.Equal(t, http.StatusUnauthorized, entries[1].Status)
	require.Equal(t, Unauthorized, entries[1].ErrorCode)
	require.Equal(t, "Unauthorized.", entries[1].ErrorMessage)

	// Entry 3: non-JSON 502 error
	require.Equal(t, "WS", entries[2].Method)
	require.Equal(t, errHTMLURL, entries[2].Path)
	require.Equal(t, "blaze-502", entries[2].RequestID)
	require.Equal(t, http.StatusBadGateway, entries[2].Status)
	require.Zero(t, entries[2].ErrorCode)
	require.NotEmpty(t, entries[2].ErrorMessage)

	// Entry 4: transport error
	require.Equal(t, "WS", entries[3].Method)
	require.Equal(t, closedURL, entries[3].Path)
	require.Equal(t, "blaze-net-err", entries[3].RequestID)
	require.Zero(t, entries[3].Status)
	require.Zero(t, entries[3].ErrorCode)
	require.NotEmpty(t, entries[3].ErrorMessage)
}

func TestRequestLog_BlazeURLSwitchDuringHandshake(t *testing.T) {
	buf := captureRequestLog(t)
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
	require.Equal(t, http.StatusBadGateway, entries[0].Status)
	require.Nil(t, entries[0].DurationMs)
}
