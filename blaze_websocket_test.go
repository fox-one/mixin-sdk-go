//go:build !js

package mixin

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func serveBlaze(t *testing.T, protocol string, handle func(*http.Request, *websocket.Conn, BlazeMessage)) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{protocol}})
		if !assert.NoError(t, err) {
			return
		}
		defer conn.CloseNow()
		assert.Equal(t, protocol, conn.Subprotocol())

		typ, frame, err := conn.Read(r.Context())
		if !assert.NoError(t, err) || !assert.Equal(t, websocket.MessageBinary, typ) {
			return
		}
		gz, err := gzip.NewReader(bytes.NewReader(frame))
		if !assert.NoError(t, err) {
			return
		}
		defer gz.Close()
		var request BlazeMessage
		if assert.NoError(t, json.NewDecoder(gz).Decode(&request)) {
			handle(r, conn, request)
		}
	}))
	t.Cleanup(server.Close)
	oldURL := blazeURL
	UseBlazeURL("ws" + strings.TrimPrefix(server.URL, "http"))
	t.Cleanup(func() { UseBlazeURL(oldURL) })
}

// Use an uncompressed gzip block so even repetitive test data exceeds 32 KiB on the wire.
func blazeFrame(t *testing.T, payload string) []byte {
	t.Helper()
	var frame bytes.Buffer
	w, err := gzip.NewWriterLevel(&frame, gzip.NoCompression)
	require.NoError(t, err)
	_, err = w.Write([]byte(payload))
	require.NoError(t, err)
	require.NoError(t, w.Close())
	return frame.Bytes()
}

func TestLoopBlazeWebSocket(t *testing.T) {
	first := blazeFrame(t, `{"action":"CREATE_MESSAGE","data":{"message_id":"first"}}`+strings.Repeat(" ", 40<<10))
	second := blazeFrame(t, `{"action":"CREATE_MESSAGE","data":{"message_id":"second"}}`)
	serveBlaze(t, "Mixin-Blaze-1", func(r *http.Request, conn *websocket.Conn, request BlazeMessage) {
		assert.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
		assert.Equal(t, "custom", r.Header.Get("X-Test"))
		assert.Equal(t, "LIST_PENDING_MESSAGES", request.Action)
		assert.NotEmpty(t, request.Id)
		assert.NoError(t, conn.Write(r.Context(), websocket.MessageBinary, first))
		assert.NoError(t, conn.Write(r.Context(), websocket.MessageBinary, second))
		// Keep the peer connected until the client cancels its read.
		_, _, _ = conn.Read(r.Context())
	})

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var received []string
	err := NewFromAccessToken("test-token").LoopBlaze(ctx, BlazeListenFunc(func(_ context.Context, msg *MessageView, _ string) error {
		received = append(received, msg.MessageID)
		msg.Ack()
		if len(received) == 2 {
			cancel()
		}
		return nil
	}), func(opts *websocket.DialOptions) {
		opts.HTTPHeader = http.Header{"X-Test": {"custom"}}
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, []string{"first", "second"}, received)
}

func TestRequestAuthorizationWebSocket(t *testing.T) {
	code := strings.Repeat("a", 40<<10)
	response := blazeFrame(t, `{"data":{"authorization_code":"`+code+`"}}`)
	serveBlaze(t, "Mixin-OAuth-1", func(r *http.Request, conn *websocket.Conn, request BlazeMessage) {
		assert.Equal(t, "REFRESH_OAUTH_CODE", request.Action)
		assert.Equal(t, map[string]any{
			"client_id": "client", "scope": "first second", "code_challenge": "challenge",
		}, request.Params)
		assert.NoError(t, conn.Write(r.Context(), websocket.MessageBinary, response))
	})

	auth, err := RequestAuthorization(t.Context(), "client", []string{"first", "second"}, "challenge")
	require.NoError(t, err)
	require.Equal(t, code, auth.AuthorizationCode)
}
