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
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		message := strings.TrimSpace(string(resp.Body))
		if len(message) > 400 {
			message = message[:400]
		}
		return nil, &upstreamError{Status: resp.StatusCode, Message: message}
	}
	return resp.Body, nil
}

func decodeObject(raw []byte, out any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return errors.New("empty JSON response")
	}
	return json.Unmarshal(raw, out)
}
