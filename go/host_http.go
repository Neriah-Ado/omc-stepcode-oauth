package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type httpSender interface {
	Do(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error)
}

const maxUpstreamJSONBytes = 4 << 20

type cpaSender struct{ callbackID string }

func (s cpaSender) Do(req pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
	var out pluginapi.HTTPResponse
	if err := hostRPC("host.http.do", map[string]any{"host_callback_id": s.callbackID, "request": req}, &out); err != nil {
		return out, err
	}
	return out, nil
}

type upstreamError struct {
	Status  int
	Code    string
	Message string
}

func (e *upstreamError) Error() string {
	if e.Code != "" && e.Message != "" {
		return fmt.Sprintf("HTTP %d, code %s: %s", e.Status, e.Code, e.Message)
	}
	if e.Message != "" {
		return fmt.Sprintf("HTTP %d: %s", e.Status, e.Message)
	}
	return fmt.Sprintf("HTTP %d", e.Status)
}

func statusOf(err error) int {
	var value *upstreamError
	if errors.As(err, &value) {
		return value.Status
	}
	return 0
}

func callJSON(sender httpSender, method, target string, headers http.Header, body any) ([]byte, error) {
	h := http.Header{"Accept": {"application/json"}, "Content-Type": {"application/json"}}
	for key, values := range headers {
		h[http.CanonicalHeaderKey(key)] = append([]string(nil), values...)
	}
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	resp, err := sender.Do(pluginapi.HTTPRequest{Method: method, URL: target, Headers: h, Body: payload})
	if err != nil {
		return nil, err
	}
	if len(resp.Body) > maxUpstreamJSONBytes {
		return nil, errors.New("upstream JSON response is too large")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		message := upstreamMessage(resp.Body, fmt.Sprintf("HTTP %d", resp.StatusCode))
		return nil, &upstreamError{Status: resp.StatusCode, Message: message}
	}
	return resp.Body, nil
}

func decodeObject(raw []byte, out any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return errors.New("empty JSON response")
	}
	if len(raw) > maxUpstreamJSONBytes {
		return errors.New("JSON response is too large")
	}
	return json.Unmarshal(raw, out)
}

func upstreamMessage(body []byte, fallback string) string {
	var payload map[string]any
	if json.Unmarshal(body, &payload) == nil {
		candidates := []any{payload["desc"], payload["message"]}
		if object, ok := payload["error"].(map[string]any); ok {
			candidates = append(candidates, object["message"])
		}
		for _, candidate := range candidates {
			if text, ok := candidate.(string); ok {
				text = strings.Map(func(r rune) rune {
					if r < 32 || r == 127 {
						return -1
					}
					return r
				}, strings.TrimSpace(text))
				if text != "" {
					if len(text) > 500 {
						text = text[:500]
					}
					return text
				}
			}
		}
	}
	return fallback
}
