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
	"slices"
	"strings"

	"go.mau.fi/util/ptr"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"

	"github.com/312-dev/matrix-xbox-bridge/pkg/xbl"
)

func (xc *XboxClient) GetChatInfo(ctx context.Context, portal *bridgev2.Portal) (*bridgev2.ChatInfo, error) {
	meta := portal.Metadata.(*PortalMetadata)
	convType := meta.Type
	if convType == "" {
		convType = xbl.ConversationOneToOne
	}
	conv, err := xc.Client.GetConversation(ctx, convType, string(portal.ID), 1)
	if err != nil {
		return nil, err
	}
	var group *xbl.Group
	if conv.Type == xbl.ConversationGroup && meta.GroupID != "" {
		group, _ = xc.Client.GetGroup(ctx, meta.GroupID)
	}
	return xc.wrapChatInfo(ctx, conv, group), nil
}

// wrapChatInfo builds the full room description for a conversation. group is
// optional and only used to name a group chat when the conversation itself
// lacks a name.
func (xc *XboxClient) wrapChatInfo(ctx context.Context, conv *xbl.Conversation, group *xbl.Group) *bridgev2.ChatInfo {
	participants := conv.Participants
	if group != nil && len(group.Participants) > 0 {
		participants = group.Participants
	}
	others := make([]string, 0, len(participants))
	for _, p := range participants {
		if p != xc.XUID {
			others = append(others, p)
		}
	}
	profiles, err := xc.Client.GetProfiles(ctx, others)
	if err != nil {
		xc.UserLogin.Log.Warn().Err(err).Msg("Failed to fetch participant profiles")
		profiles = map[string]*xbl.Profile{}
	}

	info := &bridgev2.ChatInfo{
		Members: &bridgev2.ChatMemberList{
			IsFull:           true,
			TotalMemberCount: len(others) + 1,
			MemberMap:        make(bridgev2.ChatMemberMap, len(others)+1),
			PowerLevels: &bridgev2.PowerLevelOverrides{
				// Xbox has no reactions or edits; keep the room honest.
				Events: map[event.Type]int{event.EventReaction: 99},
			},
		},
		CanBackfill: true,
	}
	info.Members.MemberMap[makeUserID(xc.XUID)] = bridgev2.ChatMember{
		EventSender: bridgev2.EventSender{IsFromMe: true, SenderLogin: xc.UserLogin.ID, Sender: makeUserID(xc.XUID)},
	}
	for _, xuid := range others {
		member := bridgev2.ChatMember{EventSender: bridgev2.EventSender{Sender: makeUserID(xuid)}}
		if p, ok := profiles[xuid]; ok {
			member.UserInfo = xc.wrapUserInfo(p)
		} else if xuid == xbl.SystemXUID {
			member.UserInfo = systemUserInfo()
		}
		info.Members.MemberMap[makeUserID(xuid)] = member
	}

	if conv.Type == xbl.ConversationGroup {
		info.Type = ptr.Ptr(database.RoomTypeGroupDM)
		name := conv.Name
		if name == "" && group != nil {
			name = group.GroupName
		}
		if name != "" {
			info.Name = ptr.Ptr(name)
		} else {
			info.Name = bridgev2.DefaultChatName
		}
		img := conv.DisplayImageURL
		if img == "" && group != nil {
			img = group.DisplayImageURL
		}
		if img != "" {
			info.Avatar = xc.wrapAvatar(img)
		}
	} else {
		info.Type = ptr.Ptr(database.RoomTypeDM)
		if len(others) == 1 {
			info.Members.OtherUserID = makeUserID(others[0])
		}
	}
	if conv.Muted {
		info.UserLocal = &bridgev2.UserLocalPortalInfo{MutedUntil: ptr.Ptr(event.MutedForever)}
	}

	groupID, channelID := "", ""
	if group != nil {
		groupID = group.GroupID
		for _, ch := range group.Channels {
			if strings.EqualFold(ch.ID, conv.ConversationID) {
				channelID = ch.ChannelID
			}
		}
	}
	info.ExtraUpdates = func(ctx context.Context, portal *bridgev2.Portal) bool {
		meta := portal.Metadata.(*PortalMetadata)
		changed := false
		if meta.Type != conv.Type {
			meta.Type = conv.Type
			changed = true
		}
		if groupID != "" && meta.GroupID != groupID {
			meta.GroupID = groupID
			changed = true
		}
		if channelID != "" && meta.ChannelID != channelID {
			meta.ChannelID = channelID
			changed = true
		}
		if conv.Type == xbl.ConversationOneToOne && len(others) == 1 && meta.OtherXUID != others[0] {
			meta.OtherXUID = others[0]
			changed = true
		}
		if !slices.Equal(meta.Participants, participants) {
			meta.Participants = slices.Clone(participants)
			changed = true
		}
		return changed
	}
	return info
}

func (xc *XboxClient) GetUserInfo(ctx context.Context, ghost *bridgev2.Ghost) (*bridgev2.UserInfo, error) {
	xuid := string(ghost.ID)
	if xuid == xbl.SystemXUID {
		return systemUserInfo(), nil
	}
	p, err := xc.Client.GetProfile(ctx, xuid)
	if err != nil {
		return nil, err
	}
	return xc.wrapUserInfo(p), nil
}

func (xc *XboxClient) wrapUserInfo(p *xbl.Profile) *bridgev2.UserInfo {
	info := &bridgev2.UserInfo{
		Name:        ptr.Ptr(xc.Main.Config.FormatDisplayname(p)),
		Identifiers: []string{"xbox:" + p.XUID},
		IsBot:       ptr.Ptr(false),
	}
	if gt := p.DisplayName(); gt != "" {
		info.Identifiers = append(info.Identifiers, "xbox-gamertag:"+gt)
	}
	if p.DisplayPicRaw != "" {
		info.Avatar = xc.wrapAvatar(p.DisplayPicRaw)
	}
	info.ExtraUpdates = func(ctx context.Context, ghost *bridgev2.Ghost) bool {
		meta := ghost.Metadata.(*GhostMetadata)
		if gt := p.DisplayName(); meta.Gamertag != gt {
			meta.Gamertag = gt
			return true
		}
		return false
	}
	return info
}

func systemUserInfo() *bridgev2.UserInfo {
	return &bridgev2.UserInfo{
		Name:  ptr.Ptr("Xbox"),
		IsBot: ptr.Ptr(true),
	}
}

func (xc *XboxClient) wrapAvatar(imageURL string) *bridgev2.Avatar {
	return &bridgev2.Avatar{
		ID: networkid.AvatarID(imageURL),
		Get: func(ctx context.Context) ([]byte, error) {
			return xc.Client.DownloadImage(ctx, imageURL)
		},
	}
}

// ResolveIdentifier accepts a gamertag ("name" or "name#1234") or a raw xuid
// and optionally opens the 1:1 conversation.
func (xc *XboxClient) ResolveIdentifier(ctx context.Context, identifier string, createChat bool) (*bridgev2.ResolveIdentifierResponse, error) {
	identifier = strings.TrimSpace(identifier)
	var profile *xbl.Profile
	var err error
	if isNumeric(identifier) {
		profile, err = xc.Client.GetProfile(ctx, identifier)
	} else {
		profile, err = xc.Client.LookupGamertag(ctx, identifier)
	}
	if err != nil {
		if xbl.IsStatus(err, 404) {
			return nil, nil
		}
		return nil, err
	}
	if profile.XUID == xc.XUID {
		return nil, fmt.Errorf("that is your own account")
	}
	ghost, err := xc.Main.Bridge.GetGhostByID(ctx, makeUserID(profile.XUID))
	if err != nil {
		return nil, err
	}
	resp := &bridgev2.ResolveIdentifierResponse{
		Ghost:    ghost,
		UserID:   makeUserID(profile.XUID),
		UserInfo: xc.wrapUserInfo(profile),
	}
	if createChat {
		conv, err := xc.Client.GetConversationWithUser(ctx, profile.XUID, 1)
		if err != nil {
			return nil, fmt.Errorf("failed to open conversation: %w", err)
		}
		if conv.Type == "" {
			conv.Type = xbl.ConversationOneToOne
		}
		if len(conv.Participants) == 0 {
			conv.Participants = []string{xc.XUID, profile.XUID}
		}
		key := xc.makePortalKey(conv.ConversationID)
		portal, err := xc.Main.Bridge.GetPortalByKey(ctx, key)
		if err != nil {
			return nil, err
		}
		resp.Chat = &bridgev2.CreateChatResponse{
			PortalKey:  key,
			Portal:     portal,
			PortalInfo: xc.wrapChatInfo(ctx, conv, nil),
		}
	}
	return resp, nil
}

func isNumeric(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
