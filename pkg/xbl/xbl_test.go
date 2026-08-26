package xbl

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"os"
	"testing"
	"time"
)

func TestTextParts(t *testing.T) {
	parts := TextParts("look at https://example.com/a?b=c and www.foo.bar then bye")
	want := []string{PartText, PartWeblink, PartText, PartWeblink, PartText}
	if len(parts) != len(want) {
		t.Fatalf("got %d parts: %+v", len(parts), parts)
	}
	for i, p := range parts {
		if p.ContentType != want[i] {
			t.Errorf("part %d: got %s want %s", i, p.ContentType, want[i])
		}
	}
	if parts[1].Text != "https://example.com/a?b=c" || parts[1].Version != 1 {
		t.Errorf("weblink part wrong: %+v", parts[1])
	}
}

func TestXboxTime(t *testing.T) {
	var m Message
	if err := json.Unmarshal([]byte(`{"timestamp":"2020-10-09T02:05:48.9846784Z","owner":2719584417856940,"sender":"123"}`), &m); err != nil {
		t.Fatal(err)
	}
	if m.Timestamp.Year() != 2020 || m.Timestamp.Nanosecond() != 984678400 {
		t.Errorf("bad timestamp %v", m.Timestamp)
	}
	if m.Owner != "2719584417856940" {
		t.Errorf("owner not decoded: %q", m.Owner)
	}
	var stub Conversation
	if err := json.Unmarshal([]byte(`{"timestamp":"0001-01-01T00:00:00","participants":null,"messages":null,"continuationToken":null}`), &stub); err != nil {
		t.Fatal(err)
	}
	if !stub.Timestamp.IsZero() {
		t.Errorf("expected zero time, got %v", stub.Timestamp)
	}
}

func TestSignatureShape(t *testing.T) {
	key, err := NewSigningKey()
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse("https://device.auth.xboxlive.com/device/authenticate")
	sig, err := key.Sign("POST", u, "", []byte(`{"a":1}`), time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 76 {
		t.Errorf("signature is %d bytes, want 76", len(raw))
	}
	// Round-trip the key through PEM and confirm the JWK is stable.
	again, err := ParseSigningKey(key.PEM())
	if err != nil {
		t.Fatal(err)
	}
	if again.ProofKey()["x"] != key.ProofKey()["x"] {
		t.Error("proof key changed after PEM round trip")
	}
}

func TestCodeFromRedirect(t *testing.T) {
	code, err := CodeFromRedirect("https://login.live.com/oauth20_desktop.srf?code=M.C123&lc=1033")
	if err != nil || code != "M.C123" {
		t.Errorf("got %q %v", code, err)
	}
	if _, err := CodeFromRedirect("https://login.live.com/oauth20_desktop.srf?error=access_denied"); err == nil {
		t.Error("expected error")
	}
}

// Needs network; proves the device-code request shape is accepted.
func TestRequestDeviceCodeLive(t *testing.T) {
	if os.Getenv("XBL_LIVE_TEST") == "" {
		t.Skip("set XBL_LIVE_TEST=1")
	}
	dc, err := RequestDeviceCode(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if dc.UserCode == "" || dc.DeviceCode == "" {
		t.Fatalf("incomplete device code: %+v", dc)
	}
	t.Logf("user code %s at %s (expires in %ds, poll %ds)", dc.UserCode, dc.VerificationURI, dc.ExpiresIn, dc.Interval)
	_, err = PollDeviceCode(context.Background(), nil, dc)
	if err != ErrAuthorizationPending {
		t.Fatalf("expected pending, got %v", err)
	}
}
