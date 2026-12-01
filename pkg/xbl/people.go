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
	"net/http"
)

const peopleBase = "https://peoplehub.xboxlive.com/users/me/people"

// Person is one entry of the account's friends list.
type Person struct {
	XUID                 string `json:"xuid"`
	Gamertag             string `json:"gamertag"`
	ModernGamertag       string `json:"modernGamertag"`
	ModernGamertagSuffix string `json:"modernGamertagSuffix"`
	DisplayPicRaw        string `json:"displayPicRaw"`
}

// Profile is the person as the profile service would describe them.
func (p *Person) Profile() *Profile {
	return &Profile{
		XUID:           p.XUID,
		Gamertag:       p.Gamertag,
		ModernGamertag: p.ModernGamertag,
		Suffix:         p.ModernGamertagSuffix,
		DisplayPicRaw:  p.DisplayPicRaw,
	}
}

// GetFriends lists the account's friends,
// whether or not there is a conversation with them.
func (c *Client) GetFriends(ctx context.Context) ([]Person, error) {
	var resp struct {
		People []Person `json:"people"`
	}
	err := c.request(ctx, http.MethodGet, peopleBase+"/friends/decoration/detail", "7", nil, &resp)
	return resp.People, err
}
