//go:build !js

package mixin

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/golang-jwt/jwt/v5"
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

func TestSignedRequestHeaders(t *testing.T) {
	_, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	client, err := NewFromKeystore(&Keystore{
		ClientID: newUUID(), SessionID: newUUID(),
		PrivateKey: base64.RawURLEncoding.EncodeToString(key),
	})
	require.NoError(t, err)

	oldAgent, oldURL := httpClient.Header.Get("User-Agent"), blazeURL
	t.Cleanup(func() {
		UseUserAgent(oldAgent)
		UseBlazeURL(oldURL)
	})
	UseUserAgent("MyApp")
	requests := make(chan http.Header, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Header
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		w.WriteHeader(http.StatusOK) // Stop the handshake after receiving the headers.
	}))
	defer server.Close()
	UseBlazeURL("ws" + strings.TrimPrefix(server.URL, "http"))

	check := func(agent, expectedID string) {
		t.Helper()
		select {
		case header := <-requests:
			id := header.Get(xRequestID)
			require.NotEmpty(t, id)
			if expectedID != "" {
				require.Equal(t, expectedID, id)
			}
			require.Equal(t, agent, header.Get("User-Agent"))
			claims := &jwt.RegisteredClaims{}
			token := strings.TrimPrefix(header.Get("Authorization"), "Bearer ")
			_, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) { return key.Public(), nil })
			require.NoError(t, err)
			require.Equal(t, id, claims.ID)
		default:
			t.Fatal("server received no request")
		}
	}

	id := newUUID()
	ctx := WithRequestID(t.Context(), id)
	_, err = client.Request(ctx).Get(server.URL)
	require.NoError(t, err)
	check("MyApp", id)

	_, _ = connectMixinBlaze(t.Context(), client, nil)
	check("MyApp", "")
	_, _ = connectMixinBlaze(ctx, client, nil)
	check("MyApp", id)

	override := newUUID()
	_, _ = connectMixinBlaze(ctx, client, nil, func(opts *websocket.DialOptions) {
		opts.HTTPHeader.Set("User-Agent", "Custom")
		opts.HTTPHeader.Set(xRequestID, override)
	})
	check("Custom", override)
}

type recordingBlazeListener struct {
	onMessage func(context.Context, *MessageView, string) error
	onAck     func(context.Context, *MessageView, string) error
}

func (l *recordingBlazeListener) OnMessage(ctx context.Context, msg *MessageView, userID string) error {
	if l.onMessage != nil {
		return l.onMessage(ctx, msg, userID)
	}
	return nil
}

func (l *recordingBlazeListener) OnAckReceipt(ctx context.Context, msg *MessageView, userID string) error {
	if l.onAck != nil {
		return l.onAck(ctx, msg, userID)
	}
	return nil
}

func TestLoopBlazeMessageIsolation(t *testing.T) {
	receiverPub, receiverKey, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	receiverSessionID := newUUID()
	receiverClient, err := NewFromKeystore(&Keystore{
		ClientID:   newUUID(),
		SessionID:  receiverSessionID,
		PrivateKey: base64.RawURLEncoding.EncodeToString(receiverKey),
	})
	require.NoError(t, err)

	_, senderKey, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	senderClient, err := NewFromKeystore(&Keystore{
		ClientID:   newUUID(),
		SessionID:  newUUID(),
		PrivateKey: base64.RawURLEncoding.EncodeToString(senderKey),
	})
	require.NoError(t, err)

	curvePub, err := publicKeyToCurve25519(receiverPub)
	require.NoError(t, err)
	sessions := []*Session{{
		SessionID: receiverSessionID,
		PublicKey: base64.RawURLEncoding.EncodeToString(curvePub),
	}}

	encReq := &MessageRequest{
		Category:   MessageCategoryPlainText,
		DataBase64: base64.RawURLEncoding.EncodeToString([]byte("secret-payload")),
	}
	require.NoError(t, senderClient.EncryptMessageRequest(encReq, sessions))
	require.Equal(t, "ENCRYPTED_TEXT", encReq.Category)

	plainData := base64.RawURLEncoding.EncodeToString([]byte("plain-payload"))
	first := blazeFrame(t, `{"id":"frame-1","action":"CREATE_MESSAGE","data":{`+
		`"conversation_id":"conv-1",`+
		`"user_id":"user-1",`+
		`"message_id":"msg-1",`+
		`"category":"ENCRYPTED_TEXT",`+
		`"data_base64":"`+encReq.DataBase64+`",`+
		`"representative_id":"rep-1",`+
		`"quote_message_id":"quote-1",`+
		`"status":"SENT",`+
		`"source":"CREATE_MESSAGE",`+
		`"created_at":"2026-01-01T00:00:00Z",`+
		`"updated_at":"2026-01-01T00:00:01Z"`+
		`}}`)
	second := blazeFrame(t, `{"id":"frame-2","action":"CREATE_MESSAGE","data":{`+
		`"message_id":"msg-2",`+
		`"category":"PLAIN_TEXT",`+
		`"data_base64":"`+plainData+`"`+
		`}}`)

	serveBlaze(t, "Mixin-Blaze-1", func(r *http.Request, conn *websocket.Conn, _ BlazeMessage) {
		assert.NoError(t, conn.Write(r.Context(), websocket.MessageBinary, first))
		assert.NoError(t, conn.Write(r.Context(), websocket.MessageBinary, second))
		_, _, _ = conn.Read(r.Context())
	})

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var received []*MessageView
	err = receiverClient.LoopBlaze(ctx, BlazeListenFunc(func(_ context.Context, msg *MessageView, _ string) error {
		received = append(received, msg)
		msg.Ack()
		if len(received) == 2 {
			cancel()
		}
		return nil
	}))
	require.ErrorIs(t, err, context.Canceled)
	require.Len(t, received, 2)
	require.NotSame(t, received[0], received[1], "each message must have its own MessageView instance")

	// Frame 1 remains intact after Frame 2 is processed.
	msg1 := received[0]
	require.Equal(t, "conv-1", msg1.ConversationID)
	require.Equal(t, "user-1", msg1.UserID)
	require.Equal(t, "msg-1", msg1.MessageID)
	require.Equal(t, MessageCategoryPlainText, msg1.Category)
	decoded1, err := base64.RawURLEncoding.DecodeString(msg1.DataBase64)
	require.NoError(t, err)
	require.Equal(t, "secret-payload", string(decoded1))
	require.Equal(t, "rep-1", msg1.RepresentativeID)
	require.Equal(t, "quote-1", msg1.QuoteMessageID)
	require.Equal(t, MessageStatusSent, msg1.Status)
	require.Equal(t, "CREATE_MESSAGE", msg1.Source)
	require.False(t, msg1.CreatedAt.IsZero())
	require.False(t, msg1.UpdatedAt.IsZero())

	// Frame 2 must not inherit any omitted fields from Frame 1.
	msg2 := received[1]
	require.Equal(t, "msg-2", msg2.MessageID)
	require.Equal(t, MessageCategoryPlainText, msg2.Category)
	require.Equal(t, plainData, msg2.DataBase64)
	require.Empty(t, msg2.ConversationID)
	require.Empty(t, msg2.UserID)
	require.Empty(t, msg2.RepresentativeID)
	require.Empty(t, msg2.QuoteMessageID)
	require.Empty(t, msg2.Status)
	require.Empty(t, msg2.Source)
	require.True(t, msg2.CreatedAt.IsZero())
	require.True(t, msg2.UpdatedAt.IsZero())
}

func TestLoopBlazeAckReceiptAndFrameIsolation(t *testing.T) {
	msgData := base64.RawURLEncoding.EncodeToString([]byte("hello"))
	createFrame := blazeFrame(t, `{"id":"f-1","action":"CREATE_MESSAGE","data":{`+
		`"conversation_id":"conv-1",`+
		`"user_id":"user-1",`+
		`"message_id":"msg-1",`+
		`"category":"PLAIN_TEXT",`+
		`"data_base64":"`+msgData+`",`+
		`"representative_id":"rep-1",`+
		`"quote_message_id":"quote-1",`+
		`"status":"SENT",`+
		`"source":"CREATE_MESSAGE",`+
		`"created_at":"2026-01-01T00:00:00Z",`+
		`"updated_at":"2026-01-01T00:00:01Z"`+
		`}}`)
	listRespFrame := blazeFrame(t, `{"id":"f-2","action":"LIST_PENDING_MESSAGES"}`)
	emptyCreateFrame := blazeFrame(t, `{"id":"f-3","action":"CREATE_MESSAGE"}`)
	ackFrame := blazeFrame(t, `{"id":"f-4","action":"ACKNOWLEDGE_MESSAGE_RECEIPT","data":{`+
		`"message_id":"ack-1",`+
		`"status":"READ",`+
		`"updated_at":"2026-01-01T00:00:05Z"`+
		`}}`)

	serveBlaze(t, "Mixin-Blaze-1", func(r *http.Request, conn *websocket.Conn, _ BlazeMessage) {
		assert.NoError(t, conn.Write(r.Context(), websocket.MessageBinary, createFrame))
		assert.NoError(t, conn.Write(r.Context(), websocket.MessageBinary, listRespFrame))
		assert.NoError(t, conn.Write(r.Context(), websocket.MessageBinary, emptyCreateFrame))
		assert.NoError(t, conn.Write(r.Context(), websocket.MessageBinary, ackFrame))
		_, _, _ = conn.Read(r.Context())
	})

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var messages []*MessageView
	var acks []*MessageView
	err := NewFromAccessToken("test-token").LoopBlaze(ctx, &recordingBlazeListener{
		onMessage: func(_ context.Context, msg *MessageView, _ string) error {
			messages = append(messages, msg)
			msg.Ack()
			return nil
		},
		onAck: func(_ context.Context, msg *MessageView, _ string) error {
			acks = append(acks, msg)
			cancel()
			return nil
		},
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Len(t, messages, 1, "frames without data must not replay the previous BlazeMessage.Data")
	require.Len(t, acks, 1)
	require.NotSame(t, messages[0], acks[0])

	ack := acks[0]
	require.Equal(t, "ack-1", ack.MessageID)
	require.Equal(t, MessageStatusRead, ack.Status)
	require.False(t, ack.UpdatedAt.IsZero())
	require.Empty(t, ack.ConversationID)
	require.Empty(t, ack.UserID)
	require.Empty(t, ack.Category)
	require.Empty(t, ack.DataBase64)
	require.Empty(t, ack.RepresentativeID)
	require.Empty(t, ack.QuoteMessageID)
	require.Empty(t, ack.Source)
	require.True(t, ack.CreatedAt.IsZero())

	// First message was not mutated by the subsequent ack frame.
	require.Equal(t, "msg-1", messages[0].MessageID)
	require.Equal(t, msgData, messages[0].DataBase64)
}
