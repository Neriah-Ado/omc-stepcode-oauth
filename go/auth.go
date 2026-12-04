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

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const staticRefreshToken = "step-static-credential"

var flowIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

type loginState struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	DeviceID     string `json:"deviceId"`
	AppID        string `json:"appId"`
	ExpiresIn    int64  `json:"expiresIn,omitempty"`
}

type credential struct {
	Type     string      `json:"type"`
	Access   string      `json:"access"`
	Refresh  string      `json:"refresh"`
	Expires  int64       `json:"expires"`
	Profile  string      `json:"profile"`
	UID      string      `json:"uid,omitempty"`
	Login    *loginState `json:"login,omitempty"`
	Disabled bool        `json:"disabled,omitempty"`
}

type pendingLogin struct {
	PollToken string
	Site      string
	FlowID    string
	ExpiresAt time.Time
}

var loginFlows struct {
	sync.Mutex
	items map[string]pendingLogin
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
	if c.Refresh == "" {
		c.Refresh = staticRefreshToken
	}
	if c.Expires == 0 {
		c.Expires = 9223372036854775807
	}
	if strings.TrimSpace(c.Profile) == "" {
		c.Profile = sitePlan
	}
	if _, ok := siteFor(c.Profile); !ok {
		return errors.New("invalid StepCode profile")
	}
	return nil
}

func parseAuth(req pluginapi.AuthParseRequest) pluginapi.AuthParseResponse {
	c, err := readCredential(req.RawJSON)
	if err != nil {
		var wrapper struct {
			Step credential `json:"step"`
		}
		if decodeObject(req.RawJSON, &wrapper) != nil || wrapper.Step.Access == "" {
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
	return pluginapi.AuthParseResponse{Handled: true, Auth: authData(c, name, "StepCode "+siteName(c.Profile), raw)}
}

func authData(c credential, fileName, label string, raw []byte) pluginapi.AuthData {
	return pluginapi.AuthData{
		Provider:    credentialProvider,
		ID:          "stepcode-" + shortID(c.Profile+"\x00"+c.Access),
		FileName:    fileName,
		Label:       label,
		StorageJSON: raw,
		Metadata:    map[string]any{"profile": c.Profile},
		Attributes:  map[string]string{"oauth_provider": c.Profile},
	}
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
		return out, fmt.Errorf("StepCode sign-in init failed: %w", err)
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
	loginFlows.Lock()
	loginFlows.items[state] = pendingLogin{PollToken: pollToken, Site: spec.ID, FlowID: answer.FlowID, ExpiresAt: expires}
	loginFlows.Unlock()
	page, _ := url.Parse(spec.AuthBase + "/cli-login-remote")
	query := page.Query()
	query.Set("flow_id", answer.FlowID)
	page.RawQuery = query.Encode()
	return pluginapi.AuthLoginStartResponse{Provider: credentialProvider, URL: page.String(), State: state, ExpiresAt: expires}, nil
}

func pollLogin(req pluginapi.AuthLoginPollRequest, sender httpSender) (pluginapi.AuthLoginPollResponse, error) {
	pending := pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusPending}
	loginFlows.Lock()
	flow, ok := loginFlows.items[req.State]
	loginFlows.Unlock()
	if !ok {
		return pending, errors.New("StepCode sign-in state is gone; sign in again")
	}
	if time.Now().After(flow.ExpiresAt) {
		loginFlows.Lock()
		delete(loginFlows.items, req.State)
		loginFlows.Unlock()
		return pending, errors.New("StepCode sign-in expired; sign in again")
	}
	spec, _ := siteFor(flow.Site)
	headers := http.Header{"Authorization": {"Bearer " + flow.PollToken}}
	raw, err := callJSON(sender, "GET", spec.AuthBase+"/api/stdhttp/v1/cli-login/poll/"+url.PathEscape(flow.FlowID), headers, nil)
	if err != nil {
		if statusOf(err) == http.StatusRequestTimeout || statusOf(err) == http.StatusTooManyRequests || statusOf(err) >= 500 {
			return pending, nil
		}
		return pending, err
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
	switch answer.State {
	case "pending":
		return pending, nil
	case "failed":
		loginFlows.Lock()
		delete(loginFlows.items, req.State)
		loginFlows.Unlock()
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: "StepCode sign-in was denied"}, nil
	case "ready":
		if answer.Credential.APIKey == "" {
			return pending, errors.New("StepCode returned no API key")
		}
		c := credential{Type: credentialProvider, Access: answer.Credential.APIKey, Refresh: staticRefreshToken, Expires: 9223372036854775807, Profile: spec.ID, UID: answer.UID}
		if answer.Credential.Login.AccessToken != "" {
			c.Login = &loginState{AccessToken: answer.Credential.Login.AccessToken, RefreshToken: answer.Credential.Login.RefreshToken, DeviceID: answer.Credential.Login.DeviceID, AppID: answer.Credential.Login.AppID, ExpiresIn: answer.Credential.Login.ExpiresIn}
		}
		rawCredential, _ := json.Marshal(c)
		loginFlows.Lock()
		delete(loginFlows.items, req.State)
		loginFlows.Unlock()
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusSuccess, Auth: authData(c, "stepcode-"+shortID(spec.ID+"\x00"+c.Access)+".json", "StepCode "+spec.Name, rawCredential)}, nil
	default:
		return pending, errors.New("StepCode returned an unknown login state")
	}
}

func refreshCredential(req pluginapi.AuthRefreshRequest) (pluginapi.AuthRefreshResponse, error) {
	c, err := readCredential(req.StorageJSON)
	if err != nil {
		return pluginapi.AuthRefreshResponse{}, err
	}
	raw, _ := json.Marshal(c)
	return pluginapi.AuthRefreshResponse{Auth: authData(c, "stepcode-"+shortID(c.Profile+"\x00"+c.Access)+".json", "StepCode "+siteName(c.Profile), raw)}, nil
}
