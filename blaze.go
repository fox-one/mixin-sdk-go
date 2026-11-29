package mixin

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/sync/errgroup"
)

const (
	writeWait  = 10 * time.Second
	pongWait   = 10 * time.Second
	pingPeriod = pongWait * 8 / 10

	ackBatch = 80

	CreateMessageAction      = "CREATE_MESSAGE"
	AcknowledgeReceiptAction = "ACKNOWLEDGE_MESSAGE_RECEIPT"
)

type BlazeMessage struct {
	Id     string          `json:"id"`
	Action string          `json:"action"`
	Params map[string]any  `json:"params,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
	Error  *Error          `json:"error,omitempty"`
}

type MessageView struct {
	ConversationID string `json:"conversation_id"`
	UserID         string `json:"user_id"`
	MessageID      string `json:"message_id"`
	Category       string `json:"category"`
	Data           string `json:"data"`
	// DataBase64 is same as Data but encoded by base64.RawURLEncoding
	DataBase64       string    `json:"data_base64"`
	RepresentativeID string    `json:"representative_id"`
	QuoteMessageID   string    `json:"quote_message_id"`
	Status           string    `json:"status"`
	Source           string    `json:"source"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`

	// ack status
	ack bool
}

func (m *MessageView) reset() {
	m.ack = false
	m.RepresentativeID = ""
	m.QuoteMessageID = ""
}

// Ack mark messageView as acked
// otherwise sdk will ack this message
func (m *MessageView) Ack() {
	m.ack = true
}

type TransferView struct {
	Type          string    `json:"type"`
	SnapshotID    string    `json:"snapshot_id"`
	CounterUserID string    `json:"counter_user_id"`
	AssetID       string    `json:"asset_id"`
	Amount        string    `json:"amount"`
	TraceID       string    `json:"trace_id"`
	Memo          string    `json:"memo"`
	CreatedAt     time.Time `json:"created_at"`
}

type SystemConversationPayload struct {
	Action        string `json:"action"`
	ParticipantID string `json:"participant_id"`
	UserID        string `json:"user_id,omitempty"`
	Role          string `json:"role,omitempty"`
}

type BlazeListener interface {
	OnAckReceipt(ctx context.Context, msg *MessageView, userID string) error
	OnMessage(ctx context.Context, msg *MessageView, userID string) error
}

type BlazeOption func(*websocket.DialOptions)

func (c *Client) LoopBlaze(ctx context.Context, listener BlazeListener, opts ...BlazeOption) error {
	// The pong callback runs synchronously in Reader, including while reading the body.
	var readTimer *time.Timer
	conn, err := connectMixinBlaze(ctx, c, func() { readTimer.Reset(pongWait) }, opts...)
	if err != nil {
		return err
	}

	defer conn.CloseNow()

	b := &blazeHandler{
		Client: c,
	}

	if err = writeMessage(ctx, conn, "LIST_PENDING_MESSAGES", nil); err != nil {
		return fmt.Errorf("write LIST_PENDING_MESSAGES failed: %w", err)
	}

	heartbeatCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	g, ctx := errgroup.WithContext(heartbeatCtx)

	g.Go(func() error {
		return tick(ctx, conn)
	})

	g.Go(func() error {
		return b.ack(ctx)
	})

	g.Go(func() error {
		var (
			blazeMessage BlazeMessage
			message      MessageView
		)

		readTimer = time.AfterFunc(pongWait, func() { cancel(context.DeadlineExceeded) })
		defer readTimer.Stop()

		for {
			readTimer.Reset(pongWait)
			err := readBinaryBlazeMessage(ctx, conn, &blazeMessage)
			readTimer.Stop()
			if err != nil {
				return err
			}

			if err := blazeMessage.Error; err != nil {
				return err
			}

			message.reset()
			if err := json.Unmarshal(blazeMessage.Data, &message); err != nil {
				continue
			}

			if IsEncryptedMessageCategory(message.Category) {
				data, err := base64.RawURLEncoding.DecodeString(message.DataBase64)
				if err != nil {
					return err
				}

				rawData, err := c.Unlock(data)
				if err != nil {
					return err
				}

				message.Category = DecryptMessageCategory(message.Category)
				message.DataBase64 = base64.RawURLEncoding.EncodeToString(rawData)
				message.Data = base64.StdEncoding.EncodeToString(rawData)
			}

			switch blazeMessage.Action {
			case CreateMessageAction:
				messageID := message.MessageID
				if err := listener.OnMessage(ctx, &message, b.ClientID); err != nil {
					return err
				}

				if !message.ack {
					b.queue.pushBack(&AcknowledgementRequest{
						MessageID: messageID,
						Status:    MessageStatusRead,
					})
				}
			case AcknowledgeReceiptAction:
				if err := listener.OnAckReceipt(ctx, &message, b.ClientID); err != nil {
					return err
				}
			}
		}
	})

	err = g.Wait()
	if cause := context.Cause(heartbeatCtx); cause != nil {
		return cause
	}
	return err
}

func tick(ctx context.Context, conn *websocket.Conn) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pingPeriod):
			if err := conn.Ping(ctx); err != nil {
				return fmt.Errorf("ping failed: %w", err)
			}
		}
	}
}

func writeMessage(ctx context.Context, conn *websocket.Conn, action string, params map[string]any) error {
	blazeMessage, err := json.Marshal(BlazeMessage{
		Id:     newUUID(),
		Action: action,
		Params: params,
	})
	if err != nil {
		return err
	}

	var compressed bytes.Buffer
	gzWriter, err := gzip.NewWriterLevel(&compressed, 3)
	if err != nil {
		return err
	}
	if _, err := gzWriter.Write(blazeMessage); err != nil {
		return err
	}

	if err := gzWriter.Close(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, writeWait)
	defer cancel()
	return conn.Write(ctx, websocket.MessageBinary, compressed.Bytes())
}

func readBinaryBlazeMessage(ctx context.Context, conn *websocket.Conn, msg *BlazeMessage) error {
	typ, r, err := conn.Reader(ctx)
	if err != nil {
		return err
	}
	if typ != websocket.MessageBinary {
		return fmt.Errorf("invalid message type %d", typ)
	}
	return parseBlazeMessage(r, msg)
}

func parseBlazeMessage(r io.Reader, msg *BlazeMessage) error {
	gzReader, err := gzip.NewReader(r)
	if err != nil {
		return err
	}

	defer gzReader.Close()
	if err := json.NewDecoder(gzReader).Decode(msg); err != nil {
		return err
	}
	// Finish the WebSocket message before asking the connection for its next reader.
	_, err = io.Copy(io.Discard, r)
	return err
}

type BlazeListenFunc func(ctx context.Context, msg *MessageView, userID string) error

func (f BlazeListenFunc) OnAckReceipt(ctx context.Context, msg *MessageView, userID string) error {
	return nil
}

func (f BlazeListenFunc) OnMessage(ctx context.Context, msg *MessageView, userID string) error {
	return f(ctx, msg, userID)
}
