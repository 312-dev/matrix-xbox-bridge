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
	"strings"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/bridgev2"

	"github.com/312-dev/matrix-xbox-bridge/pkg/xbl"
)

var (
	_ bridgev2.ContactListingNetworkAPI               = (*XboxClient)(nil)
	_ bridgev2.UserSearchingNetworkAPI                = (*XboxClient)(nil)
	_ bridgev2.PersonalFilteringCustomizingNetworkAPI = (*XboxClient)(nil)
)

// GetContactList lists the account's Xbox friends.
func (xc *XboxClient) GetContactList(ctx context.Context) ([]*bridgev2.ResolveIdentifierResponse, error) {
	return xc.listPeople(ctx, "")
}

// SearchUsers looks for query in the gamertags of the contact list.
func (xc *XboxClient) SearchUsers(ctx context.Context, query string) ([]*bridgev2.ResolveIdentifierResponse, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	return xc.listPeople(ctx, query)
}

func (xc *XboxClient) listPeople(ctx context.Context, query string) ([]*bridgev2.ResolveIdentifierResponse, error) {
	people, err := xc.Client.GetFriends(ctx)
	if err != nil {
		return nil, err
	}
	people = matchPeople(people, xc.XUID, query)
	out := make([]*bridgev2.ResolveIdentifierResponse, 0, len(people))
	for i := range people {
		resp, err := xc.wrapPerson(ctx, people[i].Profile())
		if err != nil {
			return nil, err
		}
		out = append(out, resp)
	}
	return out, nil
}

func (xc *XboxClient) wrapPerson(ctx context.Context, p *xbl.Profile) (*bridgev2.ResolveIdentifierResponse, error) {
	userID := makeUserID(p.XUID)
	ghost, err := xc.Main.Bridge.GetGhostByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	resp := &bridgev2.ResolveIdentifierResponse{Ghost: ghost, UserID: userID, UserInfo: xc.wrapUserInfo(p)}
	portal, err := xc.Main.Bridge.GetDMPortal(ctx, xc.UserLogin.ID, userID)
	if err != nil {
		return nil, err
	}
	if portal != nil && portal.MXID != "" {
		resp.Chat = &bridgev2.CreateChatResponse{PortalKey: portal.PortalKey, Portal: portal}
	}
	return resp, nil
}

// matchPeople keeps the people whose classic or modern gamertag contains
// query, ignoring case. An empty query keeps everyone but the account itself.
func matchPeople(people []xbl.Person, self, query string) []xbl.Person {
	query = strings.ToLower(query)
	var out []xbl.Person
	for _, p := range people {
		if p.XUID == "" || p.XUID == self {
			continue
		}
		if strings.Contains(strings.ToLower(p.Gamertag), query) ||
			strings.Contains(strings.ToLower(p.Profile().DisplayName()), query) {
			out = append(out, p)
		}
	}
	return out
}

// CustomizePersonalFilteringSpace names the space after the network alone,
// without the gamertag.
func (xc *XboxClient) CustomizePersonalFilteringSpace(req *mautrix.ReqCreateRoom) {
	req.Name = xc.Main.GetName().DisplayName
}
