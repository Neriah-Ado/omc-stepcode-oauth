package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type requestPlan struct {
	HTTP       pluginapi.HTTPRequest
	Credential credential
	Model      stepModel
}

func prepareRequest(req pluginapi.ExecutorRequest, sender httpSender) (requestPlan, error) {
	var plan requestPlan
	c, err := readCredential(req.StorageJSON)
	if err != nil {
		return plan, pluginabi.NewError("invalid_auth", "invalid StepCode credential", http.StatusUnauthorized)
	}
	spec, ok := siteFor(c.Profile)
	if !ok {
		return plan, pluginabi.NewError("invalid_auth", "invalid StepCode profile", http.StatusUnauthorized)
	}
	model, ok := findModel(sender, c, req.Model)
	if !ok {
		return plan, pluginabi.NewError("unknown_model", fmt.Sprintf("unknown StepCode model %q", req.Model), http.StatusBadRequest)
	}
	var chat map[string]any
	if len(req.Payload) == 0 || json.Unmarshal(req.Payload, &chat) != nil || chat == nil {
		return plan, pluginabi.NewError("invalid_request", "invalid chat completion payload", http.StatusBadRequest)
	}
	normalizeChat(chat)
	chat["model"] = model.ID
	chat["stream"] = req.Stream
	if req.Stream {
		options, _ := chat["stream_options"].(map[string]any)
		if options == nil {
			options = map[string]any{}
		}
		options["include_usage"] = true
		chat["stream_options"] = options
	}
	body, err := json.Marshal(chat)
	if err != nil {
		return plan, pluginabi.NewError("invalid_request", "could not encode chat completion payload", http.StatusBadRequest)
	}
	accept := "application/json"
	if req.Stream {
		accept = "text/event-stream"
	}
	headers := http.Header{
		"Authorization":         {"Bearer " + c.Access},
		"Content-Type":          {"application/json"},
		"Accept":                {accept},
		"User-Agent":            {fmt.Sprintf("stepcode (%s %s) stepcode-cli/%s", runtime.GOOS, runtime.GOARCH, getConfig().CLIVersion)},
		"X-Step-Client":         {"stepcode-cli"},
		"X-Step-Client-Version": {getConfig().AppVersion},
	}
	plan.HTTP = pluginapi.HTTPRequest{Method: "POST", URL: spec.openAIBase() + "/chat/completions", Headers: headers, Body: body}
	plan.Credential = c
	plan.Model = model
	return plan, nil
}

func normalizeChat(chat map[string]any) {
	if value, ok := chat["max_completion_tokens"]; ok {
		if _, exists := chat["max_tokens"]; !exists {
			chat["max_tokens"] = value
		}
		delete(chat, "max_completion_tokens")
	}
	messages, _ := chat["messages"].([]any)
	hasSystem := false
	for _, value := range messages {
		message, _ := value.(map[string]any)
		if message == nil {
			continue
		}
		if role, _ := message["role"].(string); role == "developer" {
			message["role"] = "system"
		}
		if role, _ := message["role"].(string); role == "system" {
			hasSystem = true
		}
	}
	if !hasSystem {
		chat["messages"] = append([]any{map[string]any{"role": "system", "content": "You are a helpful assistant."}}, messages...)
	}
}

func execute(req pluginapi.ExecutorRequest, sender httpSender) (pluginapi.ExecutorResponse, error) {
	release, err := acquireCredential(req.AuthID, req.StorageJSON)
	if err != nil {
		return pluginapi.ExecutorResponse{}, pluginabi.NewError("invalid_auth", "invalid StepCode credential", http.StatusUnauthorized)
	}
	defer release()
	plan, err := prepareRequest(req, sender)
	if err != nil {
		return pluginapi.ExecutorResponse{}, err
	}
	resp, err := sender.Do(plan.HTTP)
	if err != nil {
		return pluginapi.ExecutorResponse{}, pluginabi.NewError("transport_error", "StepCode upstream transport failed", http.StatusBadGateway)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return pluginapi.ExecutorResponse{}, classifyFailure(resp.StatusCode, resp.Body)
	}
	return pluginapi.ExecutorResponse{
		Payload: resp.Body,
		Headers: http.Header{"Content-Type": {"application/json"}},
		Metadata: map[string]any{
			"upstream_profile": plan.Credential.Profile,
			"upstream_model":   plan.Model.ID,
		},
	}, nil
}

type hostStreamResponse struct {
	StatusCode int         `json:"status_code"`
	Headers    http.Header `json:"headers"`
	StreamID   string      `json:"stream_id"`
}

type hostReadResponse struct {
	Payload []byte `json:"payload"`
	Error   string `json:"error"`
	Done    bool   `json:"done"`
}

func openUpstreamStream(plan requestPlan, callbackID string) (hostStreamResponse, error) {
	var response hostStreamResponse
	err := hostRPC("host.http.do_stream", map[string]any{"host_callback_id": callbackID, "request": plan.HTTP}, &response)
	return response, err
}

func readHostStream(id string) (hostReadResponse, error) {
	var response hostReadResponse
	if err := hostRPC("host.http.stream_read", map[string]any{"stream_id": id}, &response); err != nil {
		return response, err
	}
	return response, nil
}

func closeHostStream(id string) {
	_ = hostRPC("host.http.stream_close", map[string]any{"stream_id": id}, nil)
}

func emitStreamChunk(id string, payload []byte) error {
	return hostRPC("host.stream.emit", map[string]any{"stream_id": id, "payload": payload}, nil)
}

func closeStream(id, message string) {
	_ = hostRPC("host.stream.close", map[string]any{"stream_id": id, "error": message}, nil)
}

func executeStream(req pluginapi.ExecutorRequest, callbackID, streamID string, sender httpSender) (map[string]any, error) {
	if streamID == "" {
		return nil, pluginabi.NewError("invalid_request", "stream ID is required", http.StatusBadRequest)
	}
	release, err := acquireCredential(req.AuthID, req.StorageJSON)
	if err != nil {
		return nil, pluginabi.NewError("invalid_auth", "invalid StepCode credential", http.StatusUnauthorized)
	}
	plan, err := prepareRequest(req, sender)
	if err != nil {
		release()
		return nil, err
	}
	response, err := openUpstreamStream(plan, callbackID)
	if err != nil {
		release()
		return nil, pluginabi.NewError("transport_error", "StepCode upstream stream failed", http.StatusBadGateway)
	}
	if response.StreamID == "" {
		release()
		return nil, pluginabi.NewError("transport_error", "StepCode upstream stream is unavailable", http.StatusBadGateway)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		body, _ := readWholeStream(response.StreamID)
		release()
		return nil, classifyFailure(response.StatusCode, body)
	}
	go pumpStream(response.StreamID, streamID, release)
	return map[string]any{"status_code": response.StatusCode, "headers": response.Headers, "stream_id": streamID}, nil
}

func pumpStream(source, target string, release func()) {
	defer release()
	defer closeHostStream(source)
	for {
		chunk, err := readHostStream(source)
		if err != nil {
			closeStream(target, "StepCode upstream stream failed")
			return
		}
		if len(chunk.Payload) > 0 && emitStreamChunk(target, chunk.Payload) != nil {
			return
		}
		if chunk.Done {
			closeStream(target, "")
			return
		}
	}
}

func readWholeStream(id string) ([]byte, error) {
	defer closeHostStream(id)
	var out []byte
	for {
		chunk, err := readHostStream(id)
		if err != nil {
			return nil, err
		}
		out = append(out, chunk.Payload...)
		if len(out) > 1<<20 {
			return nil, errors.New("upstream error body too large")
		}
		if chunk.Done {
			return out, nil
		}
	}
}

func classifyFailure(status int, body []byte) error {
	message := upstreamMessage(body, http.StatusText(status))
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return pluginabi.NewError("invalid_auth", "StepCode credential was rejected; sign in again", status)
	case http.StatusTooManyRequests:
		return pluginabi.NewError("rate_limit", message, status)
	default:
		if message == "" {
			message = http.StatusText(status)
		}
		return pluginabi.NewError("upstream_error", message, status)
	}
}

func countTokens(req pluginapi.ExecutorRequest) (pluginapi.ExecutorResponse, error) {
	var chat map[string]any
	if len(req.Payload) == 0 || json.Unmarshal(req.Payload, &chat) != nil || chat == nil {
		return pluginapi.ExecutorResponse{}, pluginabi.NewError("invalid_request", "invalid token count payload", http.StatusBadRequest)
	}
	messages, _ := chat["messages"].([]any)
	total := int64(0)
	for _, value := range messages {
		raw, err := json.Marshal(value)
		if err != nil {
			return pluginapi.ExecutorResponse{}, pluginabi.NewError("invalid_request", "invalid token count message", http.StatusBadRequest)
		}
		total += int64(len(raw)+3) / 4
	}
	if total == 0 {
		total = int64(len(req.Payload)+3) / 4
	}
	return pluginapi.ExecutorResponse{Payload: []byte(fmt.Sprintf(`{"total_tokens":%d}`, total))}, nil
}
