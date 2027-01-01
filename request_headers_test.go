package mixin

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
)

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

	receive := func() http.Header {
		t.Helper()
		select {
		case header := <-requests:
			return header
		default:
			t.Fatal("server received no request")
			return nil
		}
	}
	check := func(expectedID string) {
		t.Helper()
		header := receive()
		id := header.Get(xRequestID)
		require.NotEmpty(t, id)
		if expectedID != "" {
			require.Equal(t, expectedID, id)
		}
		require.Equal(t, "MyApp", header.Get("User-Agent"))

		claims := &jwt.RegisteredClaims{}
		token := strings.TrimPrefix(header.Get("Authorization"), "Bearer ")
		_, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) { return key.Public(), nil })
		require.NoError(t, err)
		require.Equal(t, id, claims.ID)
	}

	id := newUUID()
	ctx := WithRequestID(context.Background(), id)
	_, err = client.Request(ctx).Get(server.URL)
	require.NoError(t, err)
	check(id)

	override := newUUID()
	_, err = client.Request(ctx).SetHeader(xRequestID, override).Get(server.URL)
	require.NoError(t, err)
	check(override)

	listener := BlazeListenFunc(func(context.Context, *MessageView, string) error { return nil })
	require.Error(t, client.LoopBlaze(context.Background(), listener))
	check("")
	require.Error(t, client.LoopBlaze(ctx, listener))
	check(id)

	_, err = RequestAuthorization(ctx, "client", nil, "challenge")
	require.Error(t, err)
	require.Equal(t, "MyApp", receive().Get("User-Agent"))

	UseUserAgent("")
	_, err = client.Request(ctx).Get(server.URL)
	require.NoError(t, err)
	require.Equal(t, defaultUserAgent(), receive().Get("User-Agent"))
}

func TestErrorCarriesRequestID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		_, _ = w.Write([]byte(`{"error":{"status":202,"code":20117,"description":"insufficient balance"}}`))
	}))
	defer server.Close()

	id := newUUID()
	err := NewFromAccessToken("token").Get(WithRequestID(context.Background(), id), server.URL, nil, nil)
	require.True(t, IsErrorCodes(err, 20117))
	require.ErrorContains(t, err, id)
}
