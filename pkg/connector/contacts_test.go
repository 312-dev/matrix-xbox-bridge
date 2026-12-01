package connector

import (
	"testing"

	"maunium.net/go/mautrix"

	"github.com/312-dev/matrix-xbox-bridge/pkg/xbl"
)

func TestMatchPeople(t *testing.T) {
	people := []xbl.Person{
		{XUID: "1", Gamertag: "Me"},
		{XUID: "2", Gamertag: "Alpha1234", ModernGamertag: "Alpha", ModernGamertagSuffix: "1234"},
		{XUID: "3", Gamertag: "Bravo"},
		{Gamertag: "Nobody"},
	}
	for query, want := range map[string]string{"": "23", "ALPHA": "2", "alpha#1": "2", "alpha12": "2", "rav": "3", "me": "", "zzz": ""} {
		got := ""
		for _, p := range matchPeople(people, "1", query) {
			got += p.XUID
		}
		if got != want {
			t.Errorf("%q: got %q, want %q", query, got, want)
		}
	}
}

func TestSpaceNameHasNoGamertag(t *testing.T) {
	req := &mautrix.ReqCreateRoom{Name: "Xbox (Alpha)"}
	(&XboxClient{Main: &XboxConnector{}}).CustomizePersonalFilteringSpace(req)
	if req.Name != "Xbox" {
		t.Errorf("got %q", req.Name)
	}
}
