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

package connector

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/status"

	"github.com/312-dev/matrix-xbox-bridge/pkg/xbl"
)

const (
	XboxBadCredentials status.BridgeStateErrorCode = "xbox-bad-credentials"
	XboxConnectError   status.BridgeStateErrorCode = "xbox-connect-error"
	XboxDisconnected   status.BridgeStateErrorCode = "xbox-transient-disconnect"
)

func init() {
	status.BridgeStateHumanErrors.Update(status.BridgeStateErrorMap{
		XboxBadCredentials: "Xbox Live rejected the saved credentials, please log in again",
		XboxConnectError:   "Could not reach Xbox Live",
		XboxDisconnected:   "Lost the realtime connection to Xbox Live, reconnecting",
	})
}

type XboxClient struct {
	Main      *XboxConnector
	UserLogin *bridgev2.UserLogin
	Client    *xbl.Client
	XUID      string

	stopLock sync.Mutex
	stop     context.CancelFunc
	// Serialises inbox syncs so a poll never races the realtime handler.
	syncLock sync.Mutex
}

var (
	_ bridgev2.NetworkAPI                    = (*XboxClient)(nil)
	_ bridgev2.BackfillingNetworkAPI         = (*XboxClient)(nil)
	_ bridgev2.ReadReceiptHandlingNetworkAPI = (*XboxClient)(nil)
	_ bridgev2.RedactionHandlingNetworkAPI   = (*XboxClient)(nil)
	_ bridgev2.DeleteChatHandlingNetworkAPI  = (*XboxClient)(nil)
	_ bridgev2.IdentifierResolvingNetworkAPI = (*XboxClient)(nil)
	_ bridgev2.NetworkAPIWithUserID          = (*XboxClient)(nil)
)

func (xc *XboxConnector) LoadUserLogin(ctx context.Context, login *bridgev2.UserLogin) error {
	meta := login.Metadata.(*UserLoginMetadata)
	auth, err := xbl.NewAuthenticator(xc.http, xc.azureApp(), meta.Tokens)
	if err != nil {
		return err
	}
	client := &XboxClient{
		Main:      xc,
		UserLogin: login,
		Client:    xbl.NewClient(xc.http, auth, xc.Config.SendsPerMinute),
		XUID:      meta.Tokens.XUID,
	}
	auth.OnChange = func(t xbl.Tokens) {
		meta.Tokens = t
		go func() {
			if err := login.Save(context.Background()); err != nil {
				login.Log.Err(err).Msg("Failed to persist refreshed tokens")
			}
		}()
	}
	login.Client = client
	return nil
}

func (xc *XboxClient) GetUserID() networkid.UserID {
	return makeUserID(xc.XUID)
}

func (xc *XboxClient) IsLoggedIn() bool {
	return xc.Client.Auth.Tokens().MSARefreshToken != ""
}

func (xc *XboxClient) IsThisUser(ctx context.Context, userID networkid.UserID) bool {
	return string(userID) == xc.XUID
}

func (xc *XboxClient) Connect(ctx context.Context) {
	if !xc.IsLoggedIn() {
		xc.UserLogin.BridgeState.Send(status.BridgeState{StateEvent: status.StateBadCredentials, Error: XboxBadCredentials})
		return
	}
	xc.UserLogin.BridgeState.Send(status.BridgeState{StateEvent: status.StateConnecting})
	if _, err := xc.Client.Auth.Header(ctx); err != nil {
		xc.reportError(err)
		return
	}
	xc.stopLock.Lock()
	if xc.stop != nil {
		xc.stop()
	}
	runCtx, cancel := context.WithCancel(xc.UserLogin.Log.WithContext(xc.Main.Bridge.BackgroundCtx))
	xc.stop = cancel
	xc.stopLock.Unlock()

	go xc.runSyncLoop(runCtx)
	go xc.runRealtime(runCtx)
	go xc.runPresence(runCtx)
}

func (xc *XboxClient) reportError(err error) {
	if errors.Is(err, xbl.ErrBadCredentials) {
		xc.UserLogin.BridgeState.Send(status.BridgeState{
			StateEvent: status.StateBadCredentials,
			Error:      XboxBadCredentials,
			Info:       map[string]any{"go_error": err.Error()},
		})
		return
	}
	xc.UserLogin.BridgeState.Send(status.BridgeState{
		StateEvent: status.StateUnknownError,
		Error:      XboxConnectError,
		Info:       map[string]any{"go_error": err.Error()},
	})
}

func (xc *XboxClient) runRealtime(ctx context.Context) {
	log := zerolog.Ctx(ctx).With().Str("component", "chat").Logger()
	conn := xbl.NewChatConn(xc.Client, log, xc.handleRealtime)
	conn.OnStateChange = func(connected bool, err error) {
		if connected {
			xc.UserLogin.BridgeState.Send(status.BridgeState{StateEvent: status.StateConnected})
			return
		}
		if errors.Is(err, xbl.ErrBadCredentials) {
			xc.reportError(err)
			return
		}
		xc.UserLogin.BridgeState.Send(status.BridgeState{
			StateEvent: status.StateTransientDisconnect,
			Error:      XboxDisconnected,
			Info:       map[string]any{"go_error": errString(err)},
		})
	}
	conn.Run(ctx)
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (xc *XboxClient) runSyncLoop(ctx context.Context) {
	interval := time.Duration(xc.Main.Config.SyncIntervalSeconds) * time.Second
	if interval < time.Minute {
		interval = time.Minute
	}
	xc.syncInbox(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			xc.syncInbox(ctx)
		}
	}
}

func (xc *XboxClient) Disconnect() {
	xc.stopLock.Lock()
	defer xc.stopLock.Unlock()
	if xc.stop != nil {
		xc.stop()
		xc.stop = nil
	}
}

// LogoutRemote has nothing to revoke server-side: Microsoft refresh tokens
// are only invalidated from the account's security page. Dropping the
// tokens is all a logout can do, and the bridge deletes the login row.
func (xc *XboxClient) LogoutRemote(ctx context.Context) {
	xc.Disconnect()
	meta := xc.UserLogin.Metadata.(*UserLoginMetadata)
	meta.Tokens = xbl.Tokens{Flow: meta.Tokens.Flow, XUID: meta.Tokens.XUID}
}
