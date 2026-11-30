package xbl

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func presenceClient(t *testing.T, rt roundTripper) *Client {
	t.Helper()
	httpClient := &http.Client{Transport: rt}
	auth, err := NewAuthenticator(httpClient, AzureApp{}, Tokens{
		XUID: "1", XSTSToken: "token", UserHash: "hash", XSTSNotAfter: time.Now().Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	return NewClient(httpClient, auth, 0)
}

func TestGetPresence(t *testing.T) {
	c := presenceClient(t, func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.String() != "https://userpresence.xboxlive.com/users/batch" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		if v := r.Header.Get("x-xbl-contract-version"); v != "3" {
			t.Errorf("contract version %q", v)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(
			`[{"xuid":"2","state":"Online"},{"xuid":"3","state":"away"},{"xuid":"4","state":"Offline"},{"xuid":"5","state":"Cloaked"}]`))}, nil
	})
	got, err := c.GetPresence(context.Background(), []string{"2", "3", "4", "5", "6"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got["2"].State != PresenceOnline || got["3"].State != PresenceAway || got["4"].State != PresenceOffline {
		t.Errorf("got %v", got)
	}
}

func TestGetPresenceBatches(t *testing.T) {
	var sizes []int
	c := presenceClient(t, func(r *http.Request) (*http.Response, error) {
		var body struct {
			Users []string `json:"users"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		sizes = append(sizes, len(body.Users))
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`[]`))}, nil
	})
	xuids := make([]string, 1101)
	for i := range xuids {
		xuids[i] = strconv.Itoa(i)
	}
	if _, err := c.GetPresence(context.Background(), xuids); err != nil {
		t.Fatal(err)
	}
	if len(sizes) != 2 || sizes[0] != 1100 || sizes[1] != 1 {
		t.Errorf("batches %v", sizes)
	}
}

func TestPresenceTitle(t *testing.T) {
	for _, tc := range []struct{ name, titles, want string }{
		{"game", `{"name":"Halo Infinite","state":"Active","placement":"Full"}`, "Halo Infinite"},
		{"dashboard behind a game", `{"name":"Home","state":"Active","placement":"Full"},{"name":"Halo","state":"Active","placement":"Full"}`, "Halo"},
		{"dashboard", `{"name":"Home","state":"Active","placement":"Full"}`, ""},
		{"background", `{"name":"Halo","state":"Active","placement":"Background"}`, ""},
		{"inactive", `{"name":"Halo","state":"Inactive","placement":"Full"}`, ""},
		{"whitespace", `{"name":" Halo\n 3 ","state":"active"}`, "Halo 3"},
	} {
		var r presenceRecord
		if err := json.Unmarshal([]byte(`{"devices":[{"titles":[`+tc.titles+`]}]}`), &r); err != nil {
			t.Fatal(err)
		}
		if got := r.title(); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
