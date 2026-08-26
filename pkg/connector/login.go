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
	"fmt"
	"net/http"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/status"

	"github.com/312-dev/matrix-xbox-bridge/pkg/xbl"
)

const (
	loginFlowAzure  = "azure"
	loginFlowDevice = "device"
)

var (
	ErrLoginTimedOut  = bridgev2.RespError{ErrCode: "FI.MAU.XBOX.LOGIN_TIMEOUT", Err: "Login timed out", StatusCode: http.StatusRequestTimeout}
	ErrLoginCancelled = bridgev2.RespError{ErrCode: "FI.MAU.XBOX.LOGIN_CANCELLED", Err: "Login cancelled", StatusCode: http.StatusBadRequest}
)

func (xc *XboxConnector) GetLoginFlows() []bridgev2.LoginFlow {
	var flows []bridgev2.LoginFlow
	if xc.Config.Azure.Enabled() {
		flows = append(flows, bridgev2.LoginFlow{
			Name:        "Microsoft account",
			Description: "Sign in through the bridge operator's registered Microsoft app and paste back the redirect URL",
			ID:          loginFlowAzure,
		})
	}
	if xc.Config.AllowFirstPartyLogin {
		flows = append(flows, bridgev2.LoginFlow{
			Name:        "Device code",
			Description: "Sign in at microsoft.com/link with a one-time code",
			ID:          loginFlowDevice,
		})
	}
	return flows
}

func (xc *XboxConnector) CreateLogin(ctx context.Context, user *bridgev2.User, flowID string) (bridgev2.LoginProcess, error) {
	switch flowID {
	case loginFlowAzure:
		if !xc.Config.Azure.Enabled() {
			return nil, bridgev2.ErrInvalidLoginFlowID
		}
		return &AzureLogin{User: user, Main: xc}, nil
	case loginFlowDevice:
		if !xc.Config.AllowFirstPartyLogin {
			return nil, bridgev2.ErrInvalidLoginFlowID
		}
		return &DeviceCodeLogin{User: user, Main: xc}, nil
	default:
		return nil, bridgev2.ErrInvalidLoginFlowID
	}
}

// finishLogin turns a completed token chain into a UserLogin and connects it.
func (xc *XboxConnector) finishLogin(ctx context.Context, user *bridgev2.User, auth *xbl.Authenticator) (*bridgev2.LoginStep, error) {
	tokens := auth.Tokens()
	if tokens.XUID == "" {
		return nil, errors.New("login completed without a xuid in the XSTS claims")
	}
	if tokens.Gamertag == "" {
		client := xbl.NewClient(xc.http, auth, 0)
		if p, err := client.GetProfile(ctx, tokens.XUID); err == nil {
			tokens.Gamertag = p.DisplayName()
		}
	}
	ul, err := user.NewLogin(ctx, &database.UserLogin{
		ID:         makeUserLoginID(tokens.XUID),
		RemoteName: tokens.Gamertag,
		RemoteProfile: status.RemoteProfile{
			Username: tokens.Gamertag,
			Name:     tokens.Gamertag,
		},
		Metadata: &UserLoginMetadata{Tokens: tokens},
	}, &bridgev2.NewLoginParams{DeleteOnConflict: true})
	if err != nil {
		return nil, fmt.Errorf("failed to save login: %w", err)
	}
	go ul.Client.Connect(ul.Log.WithContext(xc.Bridge.BackgroundCtx))
	return &bridgev2.LoginStep{
		Type:         bridgev2.LoginStepTypeComplete,
		StepID:       "com.github.312-dev.xbox.login.complete",
		Instructions: fmt.Sprintf("Successfully logged in as %s (xuid %s)", tokens.Gamertag, tokens.XUID),
		CompleteParams: &bridgev2.LoginCompleteParams{
			UserLoginID: ul.ID,
			UserLogin:   ul,
		},
	}, nil
}

// ---- Azure app: authorization code pasted back ----

type AzureLogin struct {
	User *bridgev2.User
	Main *XboxConnector
}

var _ bridgev2.LoginProcessUserInput = (*AzureLogin)(nil)

func (al *AzureLogin) Start(ctx context.Context) (*bridgev2.LoginStep, error) {
	authURL := xbl.AzureAuthorizeURL(al.Main.azureApp(), "")
	return &bridgev2.LoginStep{
		Type:   bridgev2.LoginStepTypeUserInput,
		StepID: "com.github.312-dev.xbox.login.azure.code",
		Instructions: fmt.Sprintf(
			"Open %s in a browser, sign in with the Microsoft account that owns your Xbox profile, "+
				"then paste the full URL of the page you end up on (it starts with %s).",
			authURL, al.Main.Config.Azure.RedirectURI),
		UserInputParams: &bridgev2.LoginUserInputParams{
			Fields: []bridgev2.LoginInputDataField{{
				Type:        bridgev2.LoginInputFieldTypeURL,
				ID:          "redirect_url",
				Name:        "Redirect URL",
				Description: "The URL in the address bar after signing in",
			}},
		},
	}, nil
}

func (al *AzureLogin) SubmitUserInput(ctx context.Context, input map[string]string) (*bridgev2.LoginStep, error) {
	code, err := xbl.CodeFromRedirect(input["redirect_url"])
	if err != nil {
		return nil, bridgev2.RespError{ErrCode: "FI.MAU.XBOX.BAD_REDIRECT", Err: err.Error(), StatusCode: http.StatusBadRequest}
	}
	auth, err := xbl.CompleteAzureLogin(ctx, al.Main.http, al.Main.azureApp(), code)
	if err != nil {
		return nil, fmt.Errorf("token exchange failed: %w", err)
	}
	return al.Main.finishLogin(ctx, al.User, auth)
}

func (al *AzureLogin) Cancel() {}

// ---- Device code ----

type DeviceCodeLogin struct {
	User *bridgev2.User
	Main *XboxConnector
	dc   *xbl.DeviceCode
}

var _ bridgev2.LoginProcessDisplayAndWait = (*DeviceCodeLogin)(nil)

func (dl *DeviceCodeLogin) Start(ctx context.Context) (*bridgev2.LoginStep, error) {
	dc, err := xbl.RequestDeviceCode(ctx, dl.Main.http)
	if err != nil {
		return nil, fmt.Errorf("failed to request device code: %w", err)
	}
	dl.dc = dc
	return &bridgev2.LoginStep{
		Type:   bridgev2.LoginStepTypeDisplayAndWait,
		StepID: "com.github.312-dev.xbox.login.device.code",
		Instructions: fmt.Sprintf("Open %s and enter the code below, or go straight to %s. "+
			"Sign in with the Microsoft account that owns your Xbox profile.",
			dc.VerificationURI, dc.ShortURL()),
		DisplayAndWaitParams: &bridgev2.LoginDisplayAndWaitParams{
			Type: bridgev2.LoginDisplayTypeCode,
			Data: dc.UserCode,
		},
	}, nil
}

func (dl *DeviceCodeLogin) Wait(ctx context.Context) (*bridgev2.LoginStep, error) {
	ticker := time.NewTicker(time.Duration(dl.dc.Interval) * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, ErrLoginTimedOut
			}
			return nil, ErrLoginCancelled
		case <-ticker.C:
		}
		if dl.dc.Expired(time.Now()) {
			return nil, ErrLoginTimedOut
		}
		auth, err := xbl.PollDeviceCode(ctx, dl.Main.http, dl.dc)
		if errors.Is(err, xbl.ErrAuthorizationPending) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return dl.Main.finishLogin(ctx, dl.User, auth)
	}
}

func (dl *DeviceCodeLogin) Cancel() {}
