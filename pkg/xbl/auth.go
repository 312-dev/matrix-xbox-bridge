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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Two ways to obtain the Microsoft account token that starts the Xbox chain:
//
//   - FlowAzure: an OAuth authorization-code flow against an Entra app the
//     operator registered themselves ("Personal Microsoft accounts only",
//     scopes Xboxlive.signin + Xboxlive.offline_access). This is the route
//     Home Assistant's core Xbox integration uses and the one that stays
//     inside Microsoft's identity-platform terms. It yields a user token and
//     an XSTS token; there is no device token.
//   - FlowDevice: the device-code flow with the first-party Xbox iOS app id,
//     followed by a signed device-token request and a single SISU authorize
//     call that returns user, title and XSTS tokens together. This is what
//     the official mobile app does and what xbox-message replicates.
//
// Both end with an XSTS token for relying party http://xboxlive.com, sent as
// "Authorization: XBL3.0 x=<uhs>;<token>".

type Flow string

const (
	FlowAzure  Flow = "azure"
	FlowDevice Flow = "device"
)

const (
	// First-party client id of the Xbox iOS app, used by FlowDevice only.
	XboxAppIOSClientID = "000000004c12ae6f"
	deviceCodeScope    = "service::user.auth.xboxlive.com::MBI_SSL"
	azureScope         = "Xboxlive.signin Xboxlive.offline_access"

	liveConnectURL   = "https://login.live.com/oauth20_connect.srf"
	liveTokenURL     = "https://login.live.com/oauth20_token.srf"
	liveAuthorizeURL = "https://login.live.com/oauth20_authorize.srf"
	// Redirect that shows the code in the address bar without needing a
	// server. Works for apps registered as "Mobile and desktop".
	DefaultAzureRedirectURI = "https://login.live.com/oauth20_desktop.srf"

	deviceAuthURL = "https://device.auth.xboxlive.com/device/authenticate"
	sisuAuthURL   = "https://sisu.xboxlive.com/authorize"
	userAuthURL   = "https://user.auth.xboxlive.com/user/authenticate"
	xstsAuthURL   = "https://xsts.auth.xboxlive.com/xsts/authorize"

	relyingPartyXboxLive = "http://xboxlive.com"
	relyingPartyAuth     = "http://auth.xboxlive.com"

	// Refresh a token this long before the service says it expires, so a
	// request in flight never straddles the boundary.
	tokenRefreshMargin = 5 * time.Minute
)

// AzureApp is the operator-registered Entra application used by FlowAzure.
type AzureApp struct {
	ClientID     string
	ClientSecret string
	RedirectURI  string
}

// Tokens is everything a login needs to keep authenticating. It is stored in
// the bridge database as the user login metadata, so every field must be
// JSON-serialisable and nothing else should go in here.
type Tokens struct {
	Flow Flow `json:"flow"`

	MSAAccessToken  string    `json:"msa_access_token,omitempty"`
	MSARefreshToken string    `json:"msa_refresh_token,omitempty"`
	MSAExpiry       time.Time `json:"msa_expiry,omitempty"`

	// FlowDevice only.
	SigningKeyPEM       string    `json:"signing_key_pem,omitempty"`
	DeviceID            string    `json:"device_id,omitempty"`
	DeviceToken         string    `json:"device_token,omitempty"`
	DeviceTokenNotAfter time.Time `json:"device_token_not_after,omitempty"`

	UserToken         string    `json:"user_token,omitempty"`
	UserTokenNotAfter time.Time `json:"user_token_not_after,omitempty"`

	XSTSToken    string    `json:"xsts_token,omitempty"`
	XSTSNotAfter time.Time `json:"xsts_not_after,omitempty"`
	UserHash     string    `json:"user_hash,omitempty"`
	XUID         string    `json:"xuid,omitempty"`
	Gamertag     string    `json:"gamertag,omitempty"`
}

func (t *Tokens) AuthorizationHeader() string {
	return "XBL3.0 x=" + t.UserHash + ";" + t.XSTSToken
}

func (t *Tokens) xstsValid(now time.Time) bool {
	return t.XSTSToken != "" && now.Before(t.XSTSNotAfter.Add(-tokenRefreshMargin))
}

func (t *Tokens) userTokenValid(now time.Time) bool {
	return t.UserToken != "" && now.Before(t.UserTokenNotAfter.Add(-tokenRefreshMargin))
}

func (t *Tokens) deviceTokenValid(now time.Time) bool {
	return t.DeviceToken != "" && now.Before(t.DeviceTokenNotAfter.Add(-tokenRefreshMargin))
}

func (t *Tokens) msaValid(now time.Time) bool {
	return t.MSAAccessToken != "" && now.Before(t.MSAExpiry.Add(-tokenRefreshMargin))
}

// ErrBadCredentials means the refresh token chain is dead and the user has to
// log in again. Anything else is transient.
var ErrBadCredentials = errors.New("xbl: credentials rejected, re-login required")

// XErr codes returned by XSTS / SISU when the account itself is the problem.
var xerrMessages = map[int64]string{
	2148916227: "account is banned from Xbox",
	2148916229: "account is restricted; a guardian has not granted online permission",
	2148916233: "this Microsoft account has no Xbox profile",
	2148916234: "Xbox terms of service have not been accepted",
	2148916235: "account region is not authorised for Xbox Live",
	2148916236: "proof of age required",
	2148916237: "playtime limit reached",
	2148916238: "account is under 18 and not in a family",
}

type XErrError struct {
	Code    int64
	Message string
}

func (e *XErrError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("xbl: %s (XErr %d)", e.Message, e.Code)
	}
	return fmt.Sprintf("xbl: XErr %d", e.Code)
}

func (e *XErrError) Is(target error) bool { return target == ErrBadCredentials }

// Authenticator owns a Tokens value and knows how to advance every stage of
// the chain. It is safe for concurrent use; callers get a valid
// Authorization header from Header and should never cache it.
type Authenticator struct {
	http  *http.Client
	azure AzureApp
	mu    sync.Mutex
	tok   Tokens
	key   *SigningKey
	// OnChange is called (with the lock held) whenever tokens are refreshed
	// so the caller can persist them.
	OnChange func(Tokens)
	now      func() time.Time
}

func NewAuthenticator(httpClient *http.Client, azure AzureApp, tokens Tokens) (*Authenticator, error) {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	a := &Authenticator{http: httpClient, azure: azure, tok: tokens, now: time.Now}
	if tokens.Flow == FlowDevice && tokens.SigningKeyPEM != "" {
		key, err := ParseSigningKey(tokens.SigningKeyPEM)
		if err != nil {
			return nil, fmt.Errorf("parse signing key: %w", err)
		}
		a.key = key
	}
	return a, nil
}

func (a *Authenticator) Tokens() Tokens {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.tok
}

// Header returns a currently valid Authorization header, refreshing whatever
// part of the chain has expired.
func (a *Authenticator) Header(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.ensureXSTSLocked(ctx); err != nil {
		return "", err
	}
	return a.tok.AuthorizationHeader(), nil
}

// ForceRefresh discards the XSTS token so the next Header call re-mints it.
// Used after a 401 on a service call.
func (a *Authenticator) ForceRefresh() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tok.XSTSToken = ""
	a.tok.XSTSNotAfter = time.Time{}
}

func (a *Authenticator) ensureXSTSLocked(ctx context.Context) error {
	now := a.now()
	if a.tok.xstsValid(now) {
		return nil
	}
	var err error
	switch a.tok.Flow {
	case FlowDevice:
		err = a.refreshDeviceFlowLocked(ctx, now)
	case FlowAzure:
		err = a.refreshAzureFlowLocked(ctx, now)
	default:
		return fmt.Errorf("xbl: unknown auth flow %q", a.tok.Flow)
	}
	if err != nil {
		return err
	}
	if a.OnChange != nil {
		a.OnChange(a.tok)
	}
	return nil
}

func (a *Authenticator) refreshAzureFlowLocked(ctx context.Context, now time.Time) error {
	if !a.tok.userTokenValid(now) {
		if !a.tok.msaValid(now) {
			if err := a.refreshMSALocked(ctx, azureScope); err != nil {
				return err
			}
		}
		if err := a.requestUserTokenLocked(ctx, "d="); err != nil {
			return err
		}
	}
	return a.requestXSTSLocked(ctx)
}

func (a *Authenticator) refreshDeviceFlowLocked(ctx context.Context, now time.Time) error {
	if a.key == nil {
		return fmt.Errorf("%w: device flow login has no signing key", ErrBadCredentials)
	}
	if !a.tok.msaValid(now) {
		if err := a.refreshMSALocked(ctx, deviceCodeScope); err != nil {
			return err
		}
	}
	if !a.tok.deviceTokenValid(now) {
		if err := a.requestDeviceTokenLocked(ctx); err != nil {
			return err
		}
	}
	return a.sisuAuthorizeLocked(ctx)
}

// ---- Microsoft account (login.live.com) ----

type msaTokenResponse struct {
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	UserID       string `json:"user_id"`
	Error        string `json:"error"`
	ErrorDesc    string `json:"error_description"`
}

func (a *Authenticator) refreshMSALocked(ctx context.Context, scope string) error {
	if a.tok.MSARefreshToken == "" {
		return fmt.Errorf("%w: no refresh token", ErrBadCredentials)
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {a.tok.MSARefreshToken},
		"scope":         {scope},
	}
	switch a.tok.Flow {
	case FlowDevice:
		form.Set("client_id", XboxAppIOSClientID)
	case FlowAzure:
		form.Set("client_id", a.azure.ClientID)
		if a.azure.ClientSecret != "" {
			form.Set("client_secret", a.azure.ClientSecret)
		}
	}
	resp, err := a.postForm(ctx, liveTokenURL, form)
	if err != nil {
		return err
	}
	a.applyMSALocked(resp)
	return nil
}

func (a *Authenticator) applyMSALocked(resp *msaTokenResponse) {
	a.tok.MSAAccessToken = resp.AccessToken
	if resp.RefreshToken != "" {
		a.tok.MSARefreshToken = resp.RefreshToken
	}
	a.tok.MSAExpiry = a.now().Add(time.Duration(resp.ExpiresIn) * time.Second)
}

func (a *Authenticator) postForm(ctx context.Context, endpoint string, form url.Values) (*msaTokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := a.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	var parsed msaTokenResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("msa token: HTTP %d: %s", res.StatusCode, truncate(body))
	}
	if parsed.Error != "" {
		// invalid_grant means the refresh token is dead; everything else
		// (server errors, throttling) is worth retrying later.
		if parsed.Error == "invalid_grant" || parsed.Error == "unauthorized_client" {
			return nil, fmt.Errorf("%w: %s: %s", ErrBadCredentials, parsed.Error, parsed.ErrorDesc)
		}
		return nil, fmt.Errorf("msa token: %s: %s", parsed.Error, parsed.ErrorDesc)
	}
	if parsed.AccessToken == "" {
		return nil, fmt.Errorf("msa token: HTTP %d with no access_token", res.StatusCode)
	}
	return &parsed, nil
}

// ---- Azure app: authorization code ----

// AzureAuthorizeURL is the page the user opens in a browser to grant the app
// access. After consenting they land on RedirectURI with ?code=... which the
// bridge then exchanges via CompleteAzureLogin.
func AzureAuthorizeURL(app AzureApp, state string) string {
	q := url.Values{
		"client_id":       {app.ClientID},
		"response_type":   {"code"},
		"approval_prompt": {"auto"},
		"scope":           {azureScope},
		"redirect_uri":    {app.RedirectURI},
	}
	if state != "" {
		q.Set("state", state)
	}
	return liveAuthorizeURL + "?" + q.Encode()
}

// CodeFromRedirect accepts either a bare authorization code or the full
// redirect URL the browser ended up on.
func CodeFromRedirect(input string) (string, error) {
	input = strings.TrimSpace(input)
	if !strings.Contains(input, "://") {
		if input == "" {
			return "", errors.New("empty code")
		}
		return input, nil
	}
	u, err := url.Parse(input)
	if err != nil {
		return "", err
	}
	if e := u.Query().Get("error"); e != "" {
		return "", fmt.Errorf("authorization failed: %s: %s", e, u.Query().Get("error_description"))
	}
	code := u.Query().Get("code")
	if code == "" {
		return "", errors.New("redirect URL has no code parameter")
	}
	return code, nil
}

// CompleteAzureLogin exchanges an authorization code for a full token chain.
func CompleteAzureLogin(ctx context.Context, httpClient *http.Client, app AzureApp, code string) (*Authenticator, error) {
	a, err := NewAuthenticator(httpClient, app, Tokens{Flow: FlowAzure})
	if err != nil {
		return nil, err
	}
	form := url.Values{
		"grant_type":   {"authorization_code"},
		"code":         {code},
		"scope":        {azureScope},
		"redirect_uri": {app.RedirectURI},
		"client_id":    {app.ClientID},
	}
	if app.ClientSecret != "" {
		form.Set("client_secret", app.ClientSecret)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	resp, err := a.postForm(ctx, liveTokenURL, form)
	if err != nil {
		return nil, err
	}
	a.applyMSALocked(resp)
	if err := a.requestUserTokenLocked(ctx, "d="); err != nil {
		return nil, err
	}
	if err := a.requestXSTSLocked(ctx); err != nil {
		return nil, err
	}
	return a, nil
}

// ---- Device code (first-party app id) ----

type DeviceCode struct {
	UserCode        string `json:"user_code"`
	DeviceCode      string `json:"device_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int64  `json:"expires_in"`
	Interval        int64  `json:"interval"`
	cookie          string
	issued          time.Time
}

// ShortURL is the microsoft.com/link form that pre-fills the code.
func (d *DeviceCode) ShortURL() string {
	return "https://microsoft.com/link?otc=" + url.QueryEscape(d.UserCode)
}

func (d *DeviceCode) Expired(now time.Time) bool {
	return now.After(d.issued.Add(time.Duration(d.ExpiresIn) * time.Second))
}

var ErrAuthorizationPending = errors.New("authorization_pending")

func RequestDeviceCode(ctx context.Context, httpClient *http.Client) (*DeviceCode, error) {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	form := url.Values{
		"scope":         {deviceCodeScope},
		"client_id":     {XboxAppIOSClientID},
		"response_type": {"device_code"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, liveConnectURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("device code: HTTP %d: %s", res.StatusCode, truncate(body))
	}
	var dc DeviceCode
	if err := json.Unmarshal(body, &dc); err != nil {
		return nil, fmt.Errorf("device code: %w", err)
	}
	if dc.Interval <= 0 {
		dc.Interval = 5
	}
	dc.issued = time.Now()
	// login.live.com sets a cookie on the connect call that it expects back
	// while polling.
	for _, c := range res.Cookies() {
		if dc.cookie != "" {
			dc.cookie += "; "
		}
		dc.cookie += c.Name + "=" + c.Value
	}
	return &dc, nil
}

// PollDeviceCode makes one poll attempt. It returns ErrAuthorizationPending
// while the user has not finished, and an Authenticator with the complete
// chain once they have.
func PollDeviceCode(ctx context.Context, httpClient *http.Client, dc *DeviceCode) (*Authenticator, error) {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	form := url.Values{
		"client_id":   {XboxAppIOSClientID},
		"device_code": {dc.DeviceCode},
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, liveTokenURL+"?client_id="+XboxAppIOSClientID, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if dc.cookie != "" {
		req.Header.Set("Cookie", dc.cookie)
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	var parsed msaTokenResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("device code poll: HTTP %d: %s", res.StatusCode, truncate(body))
	}
	switch parsed.Error {
	case "":
	case "authorization_pending", "slow_down":
		return nil, ErrAuthorizationPending
	default:
		return nil, fmt.Errorf("device code poll: %s: %s", parsed.Error, parsed.ErrorDesc)
	}

	key, err := NewSigningKey()
	if err != nil {
		return nil, err
	}
	a := &Authenticator{http: httpClient, key: key, now: time.Now, tok: Tokens{
		Flow:          FlowDevice,
		SigningKeyPEM: key.PEM(),
		DeviceID:      "{" + strings.ToUpper(uuid.New().String()) + "}",
	}}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.applyMSALocked(&parsed)
	if err := a.requestDeviceTokenLocked(ctx); err != nil {
		return nil, err
	}
	if err := a.sisuAuthorizeLocked(ctx); err != nil {
		return nil, err
	}
	return a, nil
}

// ---- Xbox auth services ----

type xboxTokenResponse struct {
	IssueInstant  string `json:"IssueInstant"`
	NotAfter      string `json:"NotAfter"`
	Token         string `json:"Token"`
	DisplayClaims struct {
		XUI []struct {
			UHS string `json:"uhs"`
			XID string `json:"xid"`
			GTG string `json:"gtg"`
			AGG string `json:"agg"`
		} `json:"xui"`
		XDI struct {
			DID string `json:"did"`
		} `json:"xdi"`
	} `json:"DisplayClaims"`
	XErr    int64  `json:"XErr"`
	Message string `json:"Message"`
}

func parseXboxTime(s string) time.Time {
	// 7 fractional digits; Go parses any number with the .999... layout.
	t, err := time.Parse("2006-01-02T15:04:05.9999999Z", s)
	if err != nil {
		t, _ = time.Parse(time.RFC3339Nano, s)
	}
	return t
}

func (a *Authenticator) signedPost(ctx context.Context, endpoint string, contractVersion string, payload any, sign bool) (*xboxTokenResponse, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	u, _ := url.Parse(endpoint)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-store, must-revalidate, no-cache")
	if contractVersion != "" {
		req.Header.Set("x-xbl-contract-version", contractVersion)
	}
	if sign && a.key != nil {
		sig, err := a.key.Sign(http.MethodPost, u, "", body, a.now())
		if err != nil {
			return nil, err
		}
		req.Header.Set("Signature", sig)
	}
	res, err := a.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	resBody, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	var parsed xboxTokenResponse
	_ = json.Unmarshal(resBody, &parsed)
	if parsed.XErr != 0 {
		return nil, &XErrError{Code: parsed.XErr, Message: xerrMessages[parsed.XErr]}
	}
	if xerr := res.Header.Get("x-err"); xerr != "" && res.StatusCode >= 400 {
		var code int64
		fmt.Sscan(xerr, &code)
		if code != 0 {
			return nil, &XErrError{Code: code, Message: xerrMessages[code]}
		}
	}
	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("%w: %s HTTP %d: %s", ErrBadCredentials, u.Host, res.StatusCode, truncate(resBody))
	}
	if res.StatusCode/100 != 2 {
		return nil, fmt.Errorf("%s: HTTP %d: %s", u.Host, res.StatusCode, truncate(resBody))
	}
	return &parsed, nil
}

func (a *Authenticator) requestDeviceTokenLocked(ctx context.Context) error {
	resp, err := a.signedPost(ctx, deviceAuthURL, "1", map[string]any{
		"RelyingParty": relyingPartyAuth,
		"TokenType":    "JWT",
		"Properties": map[string]any{
			"AuthMethod":   "ProofOfPossession",
			"Id":           a.tok.DeviceID,
			"DeviceType":   "iOS",
			"SerialNumber": "{" + strings.ToUpper(uuid.NewSHA1(uuid.NameSpaceOID, []byte(a.tok.DeviceID)).String()) + "}",
			"Version":      "15.6.1",
			"ProofKey":     a.key.ProofKey(),
		},
	}, true)
	if err != nil {
		return fmt.Errorf("device token: %w", err)
	}
	a.tok.DeviceToken = resp.Token
	a.tok.DeviceTokenNotAfter = parseXboxTime(resp.NotAfter)
	return nil
}

type sisuResponse struct {
	DeviceToken        string            `json:"DeviceToken"`
	UserToken          xboxTokenResponse `json:"UserToken"`
	AuthorizationToken xboxTokenResponse `json:"AuthorizationToken"`
}

func (a *Authenticator) sisuAuthorizeLocked(ctx context.Context) error {
	payload := map[string]any{
		"AccessToken":       "t=" + a.tok.MSAAccessToken,
		"AppId":             XboxAppIOSClientID,
		"DeviceToken":       a.tok.DeviceToken,
		"Sandbox":           "RETAIL",
		"UseModernGamertag": true,
		"SiteName":          "user.auth.xboxlive.com",
		"RelyingParty":      relyingPartyXboxLive,
		"ProofKey":          a.key.ProofKey(),
	}
	body, _ := json.Marshal(payload)
	u, _ := url.Parse(sisuAuthURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sisuAuthURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	sig, err := a.key.Sign(http.MethodPost, u, "", body, a.now())
	if err != nil {
		return err
	}
	req.Header.Set("Signature", sig)
	req.Header.Set("Content-Type", "application/json")
	res, err := a.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	resBody, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode/100 != 2 {
		if xerr := res.Header.Get("x-err"); xerr != "" {
			var code int64
			fmt.Sscan(xerr, &code)
			if code != 0 {
				return &XErrError{Code: code, Message: xerrMessages[code]}
			}
		}
		if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
			return fmt.Errorf("%w: sisu HTTP %d: %s", ErrBadCredentials, res.StatusCode, truncate(resBody))
		}
		return fmt.Errorf("sisu: HTTP %d: %s", res.StatusCode, truncate(resBody))
	}
	var parsed sisuResponse
	if err := json.Unmarshal(resBody, &parsed); err != nil {
		return fmt.Errorf("sisu: %w", err)
	}
	a.tok.UserToken = parsed.UserToken.Token
	a.tok.UserTokenNotAfter = parseXboxTime(parsed.UserToken.NotAfter)
	return a.applyXSTSLocked(&parsed.AuthorizationToken)
}

func (a *Authenticator) requestUserTokenLocked(ctx context.Context, rpsPrefix string) error {
	resp, err := a.signedPost(ctx, userAuthURL, "1", map[string]any{
		"RelyingParty": relyingPartyAuth,
		"TokenType":    "JWT",
		"Properties": map[string]any{
			"AuthMethod": "RPS",
			"SiteName":   "user.auth.xboxlive.com",
			"RpsTicket":  rpsPrefix + a.tok.MSAAccessToken,
		},
	}, false)
	if err != nil {
		return fmt.Errorf("user token: %w", err)
	}
	a.tok.UserToken = resp.Token
	a.tok.UserTokenNotAfter = parseXboxTime(resp.NotAfter)
	return nil
}

func (a *Authenticator) requestXSTSLocked(ctx context.Context) error {
	props := map[string]any{
		"UserTokens": []string{a.tok.UserToken},
		"SandboxId":  "RETAIL",
	}
	if a.tok.DeviceToken != "" {
		props["DeviceToken"] = a.tok.DeviceToken
	}
	resp, err := a.signedPost(ctx, xstsAuthURL, "1", map[string]any{
		"RelyingParty": relyingPartyXboxLive,
		"TokenType":    "JWT",
		"Properties":   props,
	}, false)
	if err != nil {
		return fmt.Errorf("xsts: %w", err)
	}
	return a.applyXSTSLocked(resp)
}

func (a *Authenticator) applyXSTSLocked(resp *xboxTokenResponse) error {
	if resp.Token == "" || len(resp.DisplayClaims.XUI) == 0 {
		return fmt.Errorf("%w: XSTS response missing token or claims", ErrBadCredentials)
	}
	claims := resp.DisplayClaims.XUI[0]
	a.tok.XSTSToken = resp.Token
	a.tok.XSTSNotAfter = parseXboxTime(resp.NotAfter)
	a.tok.UserHash = claims.UHS
	if claims.XID != "" {
		a.tok.XUID = claims.XID
	}
	if claims.GTG != "" {
		a.tok.Gamertag = claims.GTG
	}
	return nil
}

func truncate(b []byte) string {
	const max = 300
	if len(b) > max {
		return string(b[:max]) + "..."
	}
	return string(b)
}
