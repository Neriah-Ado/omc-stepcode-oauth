package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const staticRefreshToken = "step-static-credential"

var flowIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

const (
	maxPendingLoginFlows = 256
	maxLoginTTL          = 15 * time.Minute
	maxCredentialBytes   = 16 << 10
	maxUIDBytes          = 1024
	loginResultTTL       = time.Minute
)

type loginState struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	DeviceID     string `json:"deviceId"`
	AppID        string `json:"appId"`
	ExpiresIn    int64  `json:"expiresIn,omitempty"`
}

func (s *loginState) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	canonical := make(map[string]json.RawMessage)
	for _, key := range []string{"accessToken", "refreshToken", "deviceId", "appId", "expiresIn"} {
		if value, ok := raw[key]; ok {
			canonical[key] = value
		}
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return err
	}
	type alias loginState
	var decoded alias
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return err
	}
	*s = loginState(decoded)
	return nil
}

type credential struct {
	Type    string      `json:"type"`
	Access  string      `json:"access"`
	Refresh string      `json:"refresh"`
	Expires int64       `json:"expires"`
	Profile string      `json:"profile"`
	UID     string      `json:"uid,omitempty"`
	Login   *loginState `json:"login,omitempty"`
}

func (c *credential) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	canonical := make(map[string]json.RawMessage)
	for _, key := range []string{"type", "access", "refresh", "expires", "profile", "uid", "login"} {
		if value, ok := raw[key]; ok {
			canonical[key] = value
		}
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return err
	}
	type alias credential
	var decoded alias
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return err
	}
	*c = credential(decoded)
	return nil
}

type pendingLogin struct {
	PollToken   string
	Site        string
	FlowID      string
	ExpiresAt   time.Time
	Polling     bool
	Generation  uint64
	Ready       *credential
	CompletedAt time.Time
}

var loginFlows struct {
	sync.Mutex
	items      map[string]pendingLogin
	starting   int
	generation uint64
}

func init() { loginFlows.items = map[string]pendingLogin{} }

func readCredential(raw []byte) (credential, error) {
	var c credential
	if len(raw) == 0 || decodeObject(raw, &c) != nil || c.Type != credentialProvider || strings.TrimSpace(c.Access) == "" {
		return c, errors.New("invalid StepCode credential")
	}
	if err := normalizeCredential(&c); err != nil {
		return credential{}, err
	}
	return c, nil
}

func normalizeCredential(c *credential) error {
	if err := validateCredentialText(c.Access, "access", maxCredentialBytes, true); err != nil {
		return err
	}
	if c.Refresh != "" {
		if err := validateCredentialText(c.Refresh, "refresh", maxCredentialBytes, true); err != nil {
			return err
		}
	}
	if err := validateCredentialText(c.UID, "uid", maxUIDBytes, false); err != nil {
		return err
	}
	c.Access = strings.TrimSpace(c.Access)
	c.Refresh = strings.TrimSpace(c.Refresh)
	c.UID = strings.TrimSpace(c.UID)
	c.Profile = strings.ToLower(strings.TrimSpace(c.Profile))
	if c.Refresh == "" {
		c.Refresh = staticRefreshToken
	}
	if c.Login != nil {
		if err := validateCredentialText(c.Login.AccessToken, "login access token", maxCredentialBytes, true); err != nil {
			return err
		}
		if err := validateCredentialText(c.Login.RefreshToken, "login refresh token", maxCredentialBytes, true); err != nil {
			return err
		}
		if err := validateCredentialText(c.Login.DeviceID, "login device id", maxUIDBytes, false); err != nil {
			return err
		}
		if err := validateCredentialText(c.Login.AppID, "login app id", maxUIDBytes, false); err != nil {
			return err
		}
		if c.Login.ExpiresIn < 0 || c.Login.ExpiresIn > 24*60*60 {
			return errors.New("invalid StepCode login expiry")
		}
	}
	if c.Expires == 0 {
		c.Expires = 9223372036854775807
	}
	if strings.TrimSpace(c.Profile) == "" {
		c.Profile = getConfig().Site
	}
	if _, ok := siteFor(c.Profile); !ok {
		return errors.New("invalid StepCode profile")
	}
	return nil
}

func validateCredentialText(value, field string, limit int, required bool) error {
	if value != "" && value != strings.TrimSpace(value) {
		return fmt.Errorf("invalid StepCode credential: %s has surrounding whitespace", field)
	}
	if required && strings.TrimSpace(value) == "" {
		return fmt.Errorf("invalid StepCode credential: %s is required", field)
	}
	if len(value) > limit {
		return fmt.Errorf("invalid StepCode credential: %s is too long", field)
	}
	for _, r := range value {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return fmt.Errorf("invalid StepCode credential: %s contains control characters", field)
		}
	}
	return nil
}

func parseAuth(req pluginapi.AuthParseRequest) pluginapi.AuthParseResponse {
	if !knownAuthProvider(req.Provider) {
		return pluginapi.AuthParseResponse{Handled: false}
	}
	c, err := readCredential(req.RawJSON)
	if err != nil {
		var wrapper struct {
			Step credential `json:"step"`
		}
		if decodeObject(req.RawJSON, &wrapper) != nil || strings.TrimSpace(wrapper.Step.Access) == "" {
			return pluginapi.AuthParseResponse{Handled: false}
		}
		c = wrapper.Step
		c.Type = credentialProvider
		if err := normalizeCredential(&c); err != nil {
			return pluginapi.AuthParseResponse{Handled: false}
		}
	}
	raw, _ := json.Marshal(c)
	name := req.FileName
	if name == "" {
		name = "stepcode-" + shortID(c.Profile+"\x00"+c.Access) + ".json"
	}
	metadata := persistedMetadata(req.RawJSON, c)
	metadata["profile"] = c.Profile
	return pluginapi.AuthParseResponse{Handled: true, Auth: authDataWithMetadata(c, name, "StepCode "+siteName(c.Profile), raw, metadata)}
}

func authData(c credential, fileName, label string, raw []byte) pluginapi.AuthData {
	return authDataWithMetadata(c, fileName, label, raw, map[string]any{"profile": c.Profile})
}

func authDataWithMetadata(c credential, fileName, label string, raw []byte, metadata map[string]any) pluginapi.AuthData {
	if metadata == nil {
		metadata = map[string]any{}
	}
	metadata["profile"] = c.Profile
	metadata["type"] = credentialProvider
	metadata["oauth_provider"] = c.Profile
	a := pluginapi.AuthData{
		Provider:         credentialProvider,
		ID:               "stepcode-" + shortID(c.Profile+"\x00"+c.Access),
		FileName:         fileName,
		Label:            label,
		StorageJSON:      raw,
		Metadata:         metadata,
		Attributes:       map[string]string{"oauth_provider": c.Profile},
		NextRefreshAfter: nextRefreshTime(c),
	}
	if value, ok := metadata["prefix"].(string); ok {
		a.Prefix = value
	}
	if value, ok := metadata["proxy_url"].(string); ok {
		a.ProxyURL = value
	}
	if value, ok := metadata["disabled"].(bool); ok {
		a.Disabled = value
	}
	return a
}

func knownAuthProvider(provider string) bool {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "", pluginID, credentialProvider, sitePlan, sitePlanOversea:
		return true
	default:
		return false
	}
}

var managedMetadataKeys = map[string]struct{}{
	"note": {}, "prefix": {}, "proxy_url": {}, "priority": {}, "weight": {},
	"headers": {}, "excluded_models": {}, "model_aliases": {}, "request_retry": {},
	"disable_cooling": {}, "websockets": {}, "using_api": {}, "expired": {},
	"disabled": {}, "email": {},
}

func persistedMetadata(raw []byte, own credential) map[string]any {
	metadata := map[string]any{}
	if decodeObject(raw, &metadata) != nil || metadata == nil {
		return map[string]any{}
	}
	for key := range metadata {
		if _, allowed := managedMetadataKeys[key]; !allowed {
			delete(metadata, key)
		}
	}
	return metadata
}

func refreshMetadata(req pluginapi.AuthRefreshRequest, own credential) map[string]any {
	metadata := make(map[string]any, len(req.Metadata))
	for key, value := range req.Metadata {
		if _, allowed := managedMetadataKeys[key]; allowed {
			metadata[key] = value
		}
	}
	for key, value := range persistedMetadata(req.StorageJSON, own) {
		if _, exists := metadata[key]; !exists {
			metadata[key] = value
		}
	}
	return metadata
}

func shortID(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:6])
}

func siteName(id string) string {
	if spec, ok := siteFor(id); ok {
		return spec.Name
	}
	return id
}

func randomToken(size int) (string, error) {
	buf := make([]byte, size)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func startLogin(req pluginapi.AuthLoginStartRequest, sender httpSender) (pluginapi.AuthLoginStartResponse, error) {
	var out pluginapi.AuthLoginStartResponse
	spec, err := loginSite(req.Provider, req.Metadata, getConfig().Site)
	if err != nil {
		return out, err
	}
	pollToken, err := randomToken(32)
	if err != nil {
		return out, errors.New("cannot generate login poll token")
	}
	state, err := randomToken(16)
	if err != nil {
		return out, errors.New("cannot generate login state")
	}
	loginFlows.Lock()
	pruneLoginFlowsLocked(time.Now())
	if len(loginFlows.items)+loginFlows.starting >= maxPendingLoginFlows {
		loginFlows.Unlock()
		return out, errors.New("too many pending StepCode sign-ins; try again later")
	}
	loginFlows.starting++
	generation := loginFlows.generation
	loginFlows.Unlock()
	defer func() {
		loginFlows.Lock()
		loginFlows.starting--
		loginFlows.Unlock()
	}()
	headers := http.Header{"Authorization": {"Bearer " + pollToken}}
	body := map[string]any{
		"profile": spec.ID,
		"origin":  spec.AuthBase,
		"client": map[string]any{
			"name":     "stepcode",
			"version":  getConfig().AppVersion,
			"platform": runtime.GOOS + "-" + runtime.GOARCH,
		},
	}
	raw, err := callJSON(sender, "POST", spec.AuthBase+"/api/stdhttp/v1/cli-login/init", headers, body)
	if err != nil {
		return out, errors.New("StepCode sign-in init failed")
	}
	var answer struct {
		FlowID          string  `json:"flow_id"`
		PollIntervalSec float64 `json:"poll_interval_sec"`
		ExpiresAt       int64   `json:"expires_at"`
		Status          int     `json:"status"`
		Desc            string  `json:"desc"`
	}
	if decodeObject(raw, &answer) != nil || answer.Status != 0 || !flowIDPattern.MatchString(answer.FlowID) {
		return out, errors.New("StepCode returned an invalid login flow")
	}
	if answer.PollIntervalSec < 1 || answer.ExpiresAt <= time.Now().Unix() {
		return out, errors.New("StepCode returned an invalid login deadline")
	}
	expires := time.Unix(answer.ExpiresAt, 0).UTC()
	if expires.After(time.Now().Add(maxLoginTTL)) {
		return out, errors.New("StepCode returned an excessive login deadline")
	}
	now := time.Now()
	loginFlows.Lock()
	if generation != loginFlows.generation {
		loginFlows.Unlock()
		return out, errors.New("StepCode sign-in was cancelled; sign in again")
	}
	pruneLoginFlowsLocked(now)
	if len(loginFlows.items) >= maxPendingLoginFlows {
		loginFlows.Unlock()
		return out, errors.New("too many pending StepCode sign-ins; try again later")
	}
	loginFlows.items[state] = pendingLogin{PollToken: pollToken, Site: spec.ID, FlowID: answer.FlowID, ExpiresAt: expires, Generation: generation}
	loginFlows.Unlock()
	time.AfterFunc(time.Until(expires), func() {
		loginFlows.Lock()
		if current, exists := loginFlows.items[state]; exists && current.Generation == generation && current.FlowID == answer.FlowID {
			delete(loginFlows.items, state)
		}
		loginFlows.Unlock()
	})
	page, _ := url.Parse(spec.AuthBase + "/cli-login-remote")
	query := page.Query()
	query.Set("flow_id", answer.FlowID)
	page.RawQuery = query.Encode()
	return pluginapi.AuthLoginStartResponse{Provider: credentialProvider, URL: page.String(), State: state, ExpiresAt: expires}, nil
}

func pollLogin(req pluginapi.AuthLoginPollRequest, sender httpSender) (pluginapi.AuthLoginPollResponse, error) {
	pending := pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusPending}
	loginFlows.Lock()
	pruneLoginFlowsLocked(time.Now())
	flow, ok := loginFlows.items[req.State]
	if ok && flow.Ready != nil {
		if !flow.ExpiresAt.After(time.Now()) || time.Since(flow.CompletedAt) > loginResultTTL {
			delete(loginFlows.items, req.State)
			loginFlows.Unlock()
			return pending, errors.New("StepCode sign-in expired; sign in again")
		}
		loginFlows.Unlock()
		return successfulLogin(*flow.Ready), nil
	}
	if ok && flow.Polling {
		loginFlows.Unlock()
		return pending, nil
	}
	if ok {
		flow.Polling = true
		loginFlows.items[req.State] = flow
	}
	loginFlows.Unlock()
	defer func() {
		loginFlows.Lock()
		if current, exists := loginFlows.items[req.State]; exists && current.Polling {
			current.Polling = false
			loginFlows.items[req.State] = current
		}
		loginFlows.Unlock()
	}()
	if !ok {
		return pending, errors.New("StepCode sign-in state is gone; sign in again")
	}
	if time.Now().After(flow.ExpiresAt) {
		loginFlows.Lock()
		delete(loginFlows.items, req.State)
		loginFlows.Unlock()
		return pending, errors.New("StepCode sign-in expired; sign in again")
	}
	generation := flow.Generation
	spec, _ := siteFor(flow.Site)
	headers := http.Header{"Authorization": {"Bearer " + flow.PollToken}}
	raw, err := callJSON(sender, "GET", spec.AuthBase+"/api/stdhttp/v1/cli-login/poll/"+url.PathEscape(flow.FlowID), headers, nil)
	if err != nil {
		if statusOf(err) == http.StatusRequestTimeout || statusOf(err) == http.StatusTooManyRequests || statusOf(err) >= 500 {
			return pending, nil
		}
		return pending, errors.New("StepCode sign-in poll failed")
	}
	var answer struct {
		Status     int    `json:"status"`
		State      string `json:"state"`
		Reason     string `json:"reason"`
		UID        string `json:"uid"`
		Credential struct {
			APIKey string `json:"api_key"`
			Login  struct {
				AccessToken  string `json:"access_token"`
				RefreshToken string `json:"refresh_token"`
				DeviceID     string `json:"device_id"`
				AppID        string `json:"app_id"`
				ExpiresIn    int64  `json:"expires_in"`
			} `json:"login"`
		} `json:"credential"`
	}
	if decodeObject(raw, &answer) != nil || answer.Status != 0 {
		return pending, errors.New("StepCode returned an invalid login poll response")
	}
	loginFlows.Lock()
	current, exists := loginFlows.items[req.State]
	if !exists || current.Generation != generation || current.FlowID != flow.FlowID || current.PollToken != flow.PollToken {
		loginFlows.Unlock()
		return pending, errors.New("StepCode sign-in state is gone; sign in again")
	}
	if time.Now().After(current.ExpiresAt) {
		delete(loginFlows.items, req.State)
		loginFlows.Unlock()
		return pending, errors.New("StepCode sign-in expired; sign in again")
	}
	loginFlows.Unlock()
	switch answer.State {
	case "pending":
		return pending, nil
	case "failed":
		loginFlows.Lock()
		if current, exists := loginFlows.items[req.State]; exists && current.Generation == generation {
			delete(loginFlows.items, req.State)
		}
		loginFlows.Unlock()
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: "StepCode sign-in was denied"}, nil
	case "ready":
		if strings.TrimSpace(answer.Credential.APIKey) == "" {
			return pending, errors.New("StepCode returned no API key")
		}
		c := credential{Type: credentialProvider, Access: answer.Credential.APIKey, Refresh: staticRefreshToken, Expires: 9223372036854775807, Profile: spec.ID, UID: answer.UID}
		if answer.Credential.Login.AccessToken != "" {
			c.Login = &loginState{
				AccessToken:  answer.Credential.Login.AccessToken,
				RefreshToken: answer.Credential.Login.RefreshToken,
				DeviceID:     answer.Credential.Login.DeviceID,
				AppID:        answer.Credential.Login.AppID,
				ExpiresIn:    answer.Credential.Login.ExpiresIn,
			}
			if c.Login.ExpiresIn > 0 {
				c.Expires = time.Now().Add(time.Duration(c.Login.ExpiresIn) * time.Second).Unix()
			}
		}
		if err := normalizeCredential(&c); err != nil {
			return pending, errors.New("StepCode returned an invalid credential")
		}
		loginFlows.Lock()
		current, exists = loginFlows.items[req.State]
		if !exists || current.Generation != generation {
			loginFlows.Unlock()
			return pending, errors.New("StepCode sign-in state is gone; sign in again")
		}
		current.Ready = &c
		current.CompletedAt = time.Now()
		current.Polling = false
		loginFlows.items[req.State] = current
		loginFlows.Unlock()
		time.AfterFunc(loginResultTTL, func() {
			loginFlows.Lock()
			if latest, exists := loginFlows.items[req.State]; exists && latest.Generation == generation && latest.CompletedAt.Equal(current.CompletedAt) {
				delete(loginFlows.items, req.State)
			}
			loginFlows.Unlock()
		})
		return successfulLogin(c), nil
	default:
		return pending, errors.New("StepCode returned an unknown login state")
	}
}

func successfulLogin(c credential) pluginapi.AuthLoginPollResponse {
	raw, _ := json.Marshal(c)
	name := "stepcode-" + shortID(c.Profile+"\x00"+c.Access) + ".json"
	return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusSuccess, Auth: authData(c, name, "StepCode "+siteName(c.Profile), raw)}
}

func refreshCredential(req pluginapi.AuthRefreshRequest, sender httpSender) (pluginapi.AuthRefreshResponse, error) {
	c, err := readCredential(req.StorageJSON)
	if err != nil {
		return pluginapi.AuthRefreshResponse{}, pluginabi.NewError("invalid_auth", "invalid StepCode credential", http.StatusUnauthorized)
	}
	if c.Login == nil {
		return pluginapi.AuthRefreshResponse{}, pluginabi.NewError(pluginabi.ErrorCodeNotImplemented, "StepCode API key has no refresh contract; sign in again", http.StatusNotImplemented)
	}
	spec, _ := siteFor(c.Profile)
	headers := http.Header{
		"Content-Type":             {"application/json"},
		"Accept":                   {"application/json"},
		"Cookie":                   {"Oasis-Token=" + c.Login.AccessToken + "..." + c.Login.RefreshToken},
		"Oasis-appID":              {c.Login.AppID},
		"Oasis-Platform":           {"web"},
		"Oasis-Webid":              {c.Login.DeviceID},
		"Connect-Protocol-Version": {"1"},
	}
	raw, err := callJSON(sender, http.MethodPost, spec.AuthBase+"/ucenter/passport/step.openapi.ucenter_passport_api.PassportService/RefreshToken", headers, map[string]any{})
	if err != nil {
		if statusOf(err) == http.StatusUnauthorized || statusOf(err) == http.StatusForbidden {
			return pluginapi.AuthRefreshResponse{}, pluginabi.NewError("reauth_required", "StepCode sign-in is no longer valid; sign in again", http.StatusUnauthorized)
		}
		return pluginapi.AuthRefreshResponse{}, pluginabi.NewError(pluginabi.ErrorCodeTransientTransport, "StepCode sign-in refresh failed", http.StatusBadGateway)
	}
	var answer struct {
		AccessToken struct {
			Raw      string `json:"raw"`
			Mode     int    `json:"mode"`
			Duration int64  `json:"duration"`
		} `json:"accessToken"`
		RefreshToken struct {
			Raw string `json:"raw"`
		} `json:"refreshToken"`
	}
	if decodeObject(raw, &answer) != nil || strings.TrimSpace(answer.AccessToken.Raw) == "" {
		return pluginapi.AuthRefreshResponse{}, pluginabi.NewError(pluginabi.ErrorCodeTransientTransport, "StepCode sign-in refresh returned an invalid response", http.StatusBadGateway)
	}
	if answer.AccessToken.Mode != 2 {
		return pluginapi.AuthRefreshResponse{}, pluginabi.NewError("reauth_required", "StepCode sign-in is no longer valid; sign in again", http.StatusUnauthorized)
	}
	c.Login.AccessToken = strings.TrimSpace(answer.AccessToken.Raw)
	if value := strings.TrimSpace(answer.RefreshToken.Raw); value != "" {
		c.Login.RefreshToken = value
	}
	if answer.AccessToken.Duration > 0 {
		c.Login.ExpiresIn = answer.AccessToken.Duration
	} else if c.Login.ExpiresIn <= 0 {
		c.Login.ExpiresIn = 1800
	}
	c.Expires = time.Now().Add(time.Duration(c.Login.ExpiresIn) * time.Second).Unix()
	if err := normalizeCredential(&c); err != nil {
		return pluginapi.AuthRefreshResponse{}, pluginabi.NewError("reauth_required", "StepCode sign-in refresh returned an invalid credential", http.StatusUnauthorized)
	}
	rawCredential, _ := json.Marshal(c)
	metadata := refreshMetadata(req, c)
	metadata["profile"] = c.Profile
	return pluginapi.AuthRefreshResponse{Auth: authDataWithMetadata(c, "stepcode-"+shortID(c.Profile+"\x00"+c.Access)+".json", "StepCode "+siteName(c.Profile), rawCredential, metadata), NextRefreshAfter: nextRefreshTime(c)}, nil
}

func nextRefreshTime(c credential) time.Time {
	if c.Login == nil || c.Login.ExpiresIn <= 0 {
		return time.Time{}
	}
	now := time.Now()
	ttl := time.Duration(c.Login.ExpiresIn) * time.Second
	if c.Expires > 0 && c.Expires != 9223372036854775807 {
		expires := time.Unix(c.Expires, 0)
		if !expires.After(now) {
			return now
		}
		ttl = time.Until(expires)
	}
	lead := time.Minute
	if ttl <= 2*lead {
		lead = ttl / 2
	}
	next := now.Add(ttl - lead)
	if next.Before(now.Add(100 * time.Millisecond)) {
		next = now.Add(100 * time.Millisecond)
	}
	return next
}

func pruneLoginFlowsLocked(now time.Time) {
	for state, flow := range loginFlows.items {
		if !flow.ExpiresAt.After(now) {
			delete(loginFlows.items, state)
			continue
		}
		if flow.Ready != nil && now.Sub(flow.CompletedAt) > loginResultTTL {
			delete(loginFlows.items, state)
		}
	}
}
