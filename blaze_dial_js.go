package mixin

import (
	"context"
	"errors"
	"fmt"

	"github.com/coder/websocket"
)

func connectMixinBlaze(context.Context, Signer, func(), ...BlazeOption) (*websocket.Conn, error) {
	return nil, fmt.Errorf("Blaze requires a WebSocket Authorization header: %w", errors.ErrUnsupported)
}
