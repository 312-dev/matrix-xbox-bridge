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

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/event"

	"github.com/312-dev/matrix-xbox-bridge/pkg/xbl"
)

var generalCaps = &bridgev2.NetworkGeneralCapabilities{
	DisappearingMessages: false,
	AggressiveUpdateInfo: false,
	Provisioning: bridgev2.ProvisioningCapabilities{
		ResolveIdentifier: bridgev2.ResolveIdentifierCapabilities{
			CreateDM:       true,
			LookupUsername: true,
			ContactList:    true,
			Search:         true,
		},
	},
}

func (xc *XboxConnector) GetCapabilities() *bridgev2.NetworkGeneralCapabilities {
	return generalCaps
}

func (xc *XboxConnector) GetBridgeInfoVersion() (info, caps int) {
	return 1, 1
}

const attachmentMaxSize = 8 * 1024 * 1024

var roomCaps = &event.RoomFeatures{
	ID:            "com.github.312-dev.matrix-xbox-bridge.capabilities.2026_08_25",
	MaxTextLength: xbl.MaxTextLength,
	File: map[event.MessageType]*event.FileFeatures{
		event.MsgImage: {
			MaxSize: attachmentMaxSize,
			Caption: event.CapLevelDropped,
			MimeTypes: map[string]event.CapabilitySupportLevel{
				"image/png":  event.CapLevelFullySupported,
				"image/jpeg": event.CapLevelFullySupported,
				"image/gif":  event.CapLevelFullySupported,
			},
		},
		event.CapMsgGIF: {
			MaxSize: attachmentMaxSize,
			Caption: event.CapLevelDropped,
			MimeTypes: map[string]event.CapabilitySupportLevel{
				"image/gif": event.CapLevelFullySupported,
			},
		},
	},
	Delete:     event.CapLevelFullySupported,
	DeleteChat: true,
}

func (xc *XboxClient) GetCapabilities(ctx context.Context, portal *bridgev2.Portal) *event.RoomFeatures {
	return roomCaps
}
