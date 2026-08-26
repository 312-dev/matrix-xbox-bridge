// matrix-xbox-bridge - A Matrix-Xbox Live messaging puppeting bridge.
// Copyright (C) 2026 Grayson Adams
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package xbl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/coder/websocket"
	"github.com/rs/zerolog"
)

// Real-time delivery uses the chat service websocket, not RTA. The client
// connects with a short-lived AuthKey, identifies itself with WhoAmI, joins
// its own XboxMessage channel as a lurker, and then receives every inbox
// event as an XboxMessage frame. The official client forces a reconnect
// every 90 minutes; the server sends NoOp frames as its heartbeat and
// nothing else, so silence beyond a few minutes is treated as a dead socket.

const (
	chatForcedReconnect = 90 * time.Minute
	chatSilenceTimeout  = 5 * time.Minute
	chatPingInterval    = 60 * time.Second
	chatMinBackoff      = 2 * time.Second
	chatMaxBackoff      = 5 * time.Minute
)

// ChatHandler receives decoded XboxMessage payloads. Frames that are not
// XboxMessage are handled internally.
type ChatHandler func(payload *ChatPayload)

// ChatConn is one long-lived subscription that survives reconnects. Run
// blocks until ctx is cancelled.
type ChatConn struct {
	client  *Client
	log     zerolog.Logger
	handler ChatHandler
	// OnStateChange reports connected (true) / disconnected (false, with the
	// reason) transitions so the bridge can publish them.
	OnStateChange func(connected bool, err error)
}

func NewChatConn(client *Client, log zerolog.Logger, handler ChatHandler) *ChatConn {
	return &ChatConn{client: client, log: log, handler: handler}
}

func (cc *ChatConn) Run(ctx context.Context) {
	backoff := chatMinBackoff
	for {
		start := time.Now()
		err := cc.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if cc.OnStateChange != nil {
			cc.OnStateChange(false, err)
		}
		// A session that lived a while earned a fresh backoff.
		if time.Since(start) > 2*time.Minute {
			backoff = chatMinBackoff
		}
		if errors.Is(err, ErrBadCredentials) {
			// Nothing to retry until the user logs in again; the bridge
			// state machine takes it from here.
			return
		}
		if errors.Is(err, errForcedReconnect) {
			backoff = chatMinBackoff
		} else {
			cc.log.Warn().Err(err).Dur("retry_in", backoff).Msg("Chat socket closed, reconnecting")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, chatMaxBackoff)
	}
}

var errForcedReconnect = errors.New("scheduled reconnect")

func (cc *ChatConn) runOnce(ctx context.Context) error {
	authKey, err := cc.client.GetChatAuthKey(ctx)
	if err != nil {
		return fmt.Errorf("chat auth: %w", err)
	}
	xuid := cc.client.XUID()
	wsURL := fmt.Sprintf("wss://chat.xboxlive.com/users/xuid(%s)/chat/connect?AuthKey=%s", xuid, url.QueryEscape(authKey))
	dialCtx, cancelDial := context.WithTimeout(ctx, 30*time.Second)
	conn, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		Subprotocols: []string{"chat"},
		HTTPClient:   &http.Client{Timeout: 30 * time.Second},
	})
	cancelDial()
	if err != nil {
		return fmt.Errorf("chat dial: %w", err)
	}
	conn.SetReadLimit(4 << 20)
	defer conn.Close(websocket.StatusNormalClosure, "bye")

	connCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	send := func(frame any) error {
		data, err := json.Marshal(frame)
		if err != nil {
			return err
		}
		return conn.Write(connCtx, websocket.MessageText, data)
	}
	if err := send(map[string]any{
		"messageType":  ChatFrameWhoAmI,
		"channel":      ChatChannel{Type: "System"},
		"clientSeqNum": cc.client.nextSeq(),
	}); err != nil {
		return fmt.Errorf("chat WhoAmI: %w", err)
	}

	frames := make(chan *ChatFrame, 16)
	readErr := make(chan error, 1)
	go func() {
		defer close(frames)
		for {
			typ, data, err := conn.Read(connCtx)
			if err != nil {
				readErr <- err
				return
			}
			if typ != websocket.MessageText {
				continue
			}
			var frame ChatFrame
			if err := json.Unmarshal(data, &frame); err != nil {
				cc.log.Debug().Err(err).Msg("Undecodable chat frame")
				continue
			}
			select {
			case frames <- &frame:
			case <-connCtx.Done():
				return
			}
		}
	}()

	forced := time.NewTimer(chatForcedReconnect)
	defer forced.Stop()
	silence := time.NewTimer(chatSilenceTimeout)
	defer silence.Stop()
	ping := time.NewTicker(chatPingInterval)
	defer ping.Stop()
	joined := false

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-readErr:
			return fmt.Errorf("chat read: %w", err)
		case <-forced.C:
			return errForcedReconnect
		case <-silence.C:
			return errors.New("chat socket silent for too long")
		case <-ping.C:
			pingCtx, cancelPing := context.WithTimeout(connCtx, 10*time.Second)
			err := conn.Ping(pingCtx)
			cancelPing()
			if err != nil {
				return fmt.Errorf("chat ping: %w", err)
			}
		case frame, ok := <-frames:
			if !ok {
				return errors.New("chat reader stopped")
			}
			silence.Reset(chatSilenceTimeout)
			switch frame.MessageType {
			case ChatFrameWhoAmI:
				id := frame.SenderXUID
				if id == "" {
					id = xuid
				}
				if err := send(map[string]any{
					"messageType":  ChatFrameJoinChannel,
					"channel":      ChatChannel{Type: "XboxMessage", ID: id},
					"flagLurk":     true,
					"clientSeqNum": cc.client.nextSeq(),
				}); err != nil {
					return fmt.Errorf("chat JoinChannel: %w", err)
				}
			case ChatFrameJoinChannel:
				if !joined {
					joined = true
					cc.log.Info().Msg("Chat socket connected")
					if cc.OnStateChange != nil {
						cc.OnStateChange(true, nil)
					}
				}
			case ChatFrameXboxMessage:
				var payload ChatPayload
				if err := json.Unmarshal(frame.Payload, &payload); err != nil {
					cc.log.Warn().Err(err).Msg("Undecodable XboxMessage payload")
					continue
				}
				cc.handler(&payload)
			case ChatFrameNoOp, "UserInfo", "LeaveChannel", "BasicText", "Horizons":
				// Heartbeat and group-voice chatter; nothing to bridge.
			default:
				cc.log.Debug().Str("type", frame.MessageType).Msg("Unhandled chat frame")
			}
		}
	}
}
