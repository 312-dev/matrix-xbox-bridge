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
	_ "embed"
	"strings"
	"text/template"

	up "go.mau.fi/util/configupgrade"
	"gopkg.in/yaml.v3"

	"github.com/312-dev/matrix-xbox-bridge/pkg/xbl"
)

//go:embed example-config.yaml
var ExampleConfig string

type AzureConfig struct {
	ClientID     string `yaml:"client_id"`
	ClientSecret string `yaml:"client_secret"`
	RedirectURI  string `yaml:"redirect_uri"`
}

func (a AzureConfig) Enabled() bool { return a.ClientID != "" }

type Config struct {
	Azure                AzureConfig `yaml:"azure"`
	AllowFirstPartyLogin bool        `yaml:"allow_first_party_login"`
	DisplaynameTemplate  string      `yaml:"displayname_template"`
	SyncIntervalSeconds  int         `yaml:"sync_interval_seconds"`
	BackfillLimit        int         `yaml:"backfill_limit"`
	MaxChatAgeDays       int         `yaml:"max_chat_age_days"`
	SendsPerMinute       int         `yaml:"sends_per_minute"`
	BridgeSystemMessages bool        `yaml:"bridge_system_messages"`

	PresenceIntervalSeconds int `yaml:"presence_interval_seconds"`

	displaynameTemplate *template.Template `yaml:"-"`
}

type umConfig Config

func (c *Config) UnmarshalYAML(node *yaml.Node) error {
	if err := node.Decode((*umConfig)(c)); err != nil {
		return err
	}
	return c.PostProcess()
}

func (c *Config) PostProcess() error {
	var err error
	c.displaynameTemplate, err = template.New("displayname").Parse(c.DisplaynameTemplate)
	return err
}

type DisplaynameTemplateArgs struct {
	Gamertag       string
	ModernGamertag string
	Suffix         string
	XUID           string
}

func (c *Config) FormatDisplayname(p *xbl.Profile) string {
	var buf strings.Builder
	_ = c.displaynameTemplate.Execute(&buf, DisplaynameTemplateArgs{
		Gamertag:       p.Gamertag,
		ModernGamertag: p.ModernGamertag,
		Suffix:         p.Suffix,
		XUID:           p.XUID,
	})
	name := strings.TrimSpace(buf.String())
	if name == "" {
		name = p.DisplayName()
	}
	if name == "" {
		name = p.XUID
	}
	return name
}

func upgradeConfig(helper up.Helper) {
	helper.Copy(up.Str, "azure", "client_id")
	helper.Copy(up.Str, "azure", "client_secret")
	helper.Copy(up.Str, "azure", "redirect_uri")
	helper.Copy(up.Bool, "allow_first_party_login")
	helper.Copy(up.Str, "displayname_template")
	helper.Copy(up.Int, "sync_interval_seconds")
	helper.Copy(up.Int, "backfill_limit")
	helper.Copy(up.Int, "max_chat_age_days")
	helper.Copy(up.Int, "sends_per_minute")
	helper.Copy(up.Bool, "bridge_system_messages")
	helper.Copy(up.Int, "presence_interval_seconds")
}

func (xc *XboxConnector) GetConfig() (string, any, up.Upgrader) {
	return ExampleConfig, &xc.Config, &up.StructUpgrader{
		SimpleUpgrader: up.SimpleUpgrader(upgradeConfig),
		Base:           ExampleConfig,
	}
}
