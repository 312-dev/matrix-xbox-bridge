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
	"fmt"
	"net/http"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/commands"
	"maunium.net/go/mautrix/bridgev2/database"

	"github.com/312-dev/matrix-xbox-bridge/pkg/xbl"
)

type XboxConnector struct {
	Bridge *bridgev2.Bridge
	Config Config
	http   *http.Client
}

var _ bridgev2.NetworkConnector = (*XboxConnector)(nil)
var _ bridgev2.ConfigValidatingNetwork = (*XboxConnector)(nil)

func (xc *XboxConnector) Init(bridge *bridgev2.Bridge) {
	xc.Bridge = bridge
	xc.http = &http.Client{Timeout: 60 * time.Second}
	bridge.Commands.(*commands.Processor).AddHandlers(cmdFixMedia)
}

func (xc *XboxConnector) Start(ctx context.Context) error {
	return nil
}

func (xc *XboxConnector) GetName() bridgev2.BridgeName {
	return bridgev2.BridgeName{
		DisplayName:          "Xbox",
		NetworkURL:           "https://www.xbox.com",
		NetworkIcon:          "",
		NetworkID:            "xbox",
		BeeperBridgeType:     "github.com/312-dev/matrix-xbox-bridge",
		DefaultPort:          29339,
		DefaultCommandPrefix: "!xbox",
	}
}

func (xc *XboxConnector) GetDBMetaTypes() database.MetaTypes {
	return database.MetaTypes{
		Portal:    func() any { return &PortalMetadata{} },
		Ghost:     func() any { return &GhostMetadata{} },
		Message:   nil,
		Reaction:  nil,
		UserLogin: func() any { return &UserLoginMetadata{} },
	}
}

func (xc *XboxConnector) ValidateConfig() error {
	if !xc.Config.Azure.Enabled() && !xc.Config.AllowFirstPartyLogin {
		return fmt.Errorf("network.azure.client_id is empty and allow_first_party_login is false: no login flow is available")
	}
	if xc.Config.Azure.ClientID != "" && xc.Config.Azure.RedirectURI == "" {
		xc.Config.Azure.RedirectURI = xbl.DefaultAzureRedirectURI
	}
	return nil
}

func (xc *XboxConnector) azureApp() xbl.AzureApp {
	return xbl.AzureApp{
		ClientID:     xc.Config.Azure.ClientID,
		ClientSecret: xc.Config.Azure.ClientSecret,
		RedirectURI:  xc.Config.Azure.RedirectURI,
	}
}
