package xbl

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestGetFriends(t *testing.T) {
	c := presenceClient(t, func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.String() != "https://peoplehub.xboxlive.com/users/me/people/friends/decoration/detail" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		if v := r.Header.Get("x-xbl-contract-version"); v != "7" {
			t.Errorf("contract version %q", v)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(
			`{"people":[{"xuid":"2","gamertag":"Alpha1234","modernGamertag":"Alpha","modernGamertagSuffix":"1234","displayPicRaw":"https://x/y"}]}`))}, nil
	})
	people, err := c.GetFriends(context.Background())
	if err != nil || len(people) != 1 {
		t.Fatalf("got %v, %v", people, err)
	}
	p := people[0].Profile()
	if p.XUID != "2" || p.DisplayName() != "Alpha#1234" || p.Gamertag != "Alpha1234" || p.DisplayPicRaw != "https://x/y" {
		t.Errorf("got %+v", p)
	}
}
