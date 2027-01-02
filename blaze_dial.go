//go:build !js

package mixin

import (
	"context"
	"net/http"
	"time"

	"github.com/coder/websocket"
)

func connectMixinBlaze(ctx context.Context, s Signer, onPong func(), opts ...BlazeOption) (*websocket.Conn, error) {
	dialOpts := &websocket.DialOptions{
		Subprotocols: []string{"Mixin-Blaze-1"},
		HTTPHeader:   make(http.Header),
	}
	for _, opt := range opts {
		opt(dialOpts)
	}
	header := dialOpts.HTTPHeader.Clone()
	if header == nil {
		header = make(http.Header)
	}
	if header.Get("User-Agent") == "" {
		header.Set("User-Agent", httpClient.Header.Get("User-Agent"))
	}
	userAgent := header.Get("User-Agent")
	requestID := ensureRequestID(ctx, header)
	token := s.SignToken(SignRaw("GET", "/", nil), requestID, time.Minute)
	header.Set("Authorization", "Bearer "+token)
	dialOpts.HTTPHeader = header

	userOnPong := dialOpts.OnPongReceived
	dialOpts.OnPongReceived = func(ctx context.Context, payload []byte) {
		onPong()
		if userOnPong != nil {
			userOnPong(ctx, payload)
		}
	}

	targetURL := blazeURL
	conn, resp, err := websocket.Dial(ctx, targetURL, dialOpts)
	logBlazeConnect(targetURL, requestID, userAgent, resp, err)
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(-1)
	return conn, nil
}
