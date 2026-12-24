package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type requestPlan struct {
	HTTP       pluginapi.HTTPRequest
	Credential credential
	Model      stepModel
}

const (
	maxExecutorBodyBytes = 4 << 20
	maxEmptyStreamReads  = 100
)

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
	var message map[string]any
	decoder := json.NewDecoder(bytes.NewReader(req.Payload))
	decoder.UseNumber()
	if len(req.Payload) == 0 || decoder.Decode(&message) != nil || message == nil {
		return plan, pluginabi.NewError(pluginabi.ErrorCodeRequestScoped, "invalid Messages payload", http.StatusBadRequest)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return plan, pluginabi.NewError(pluginabi.ErrorCodeRequestScoped, "Messages payload must contain one JSON object", http.StatusBadRequest)
	}
	messages, ok := message["messages"].([]any)
	if !ok || len(messages) == 0 {
		return plan, pluginabi.NewError(pluginabi.ErrorCodeRequestScoped, "Messages payload must contain messages", http.StatusBadRequest)
	}
	for _, value := range messages {
		item, ok := value.(map[string]any)
		if !ok {
			return plan, pluginabi.NewError(pluginabi.ErrorCodeRequestScoped, "Messages entries must be objects", http.StatusBadRequest)
		}
		role, _ := item["role"].(string)
		if strings.TrimSpace(role) == "" {
			return plan, pluginabi.NewError(pluginabi.ErrorCodeRequestScoped, "Messages entries must contain a role", http.StatusBadRequest)
		}
		if _, exists := item["content"]; !exists {
			return plan, pluginabi.NewError(pluginabi.ErrorCodeRequestScoped, "Messages entries must contain content", http.StatusBadRequest)
		}
	}
	maxTokens, ok := message["max_tokens"].(json.Number)
	tokenCount, err := maxTokens.Int64()
	if !ok || err != nil || tokenCount <= 0 {
		return plan, pluginabi.NewError(pluginabi.ErrorCodeRequestScoped, "Messages payload must contain a positive integer max_tokens", http.StatusBadRequest)
	}
	message["model"] = model.ID
	message["stream"] = req.Stream
	body, err := json.Marshal(message)
	if err != nil {
		return plan, pluginabi.NewError(pluginabi.ErrorCodeRequestScoped, "could not encode chat completion payload", http.StatusBadRequest)
	}
	accept := "application/json"
	if req.Stream {
		accept = "text/event-stream"
	}
	headers := http.Header{
		"Authorization":         {"Bearer " + c.Access},
		"Content-Type":          {"application/json"},
		"Accept":                {accept},
		"Anthropic-Version":     {"2023-06-01"},
		"User-Agent":            {fmt.Sprintf("stepcode (%s %s) stepcode-cli/%s", runtime.GOOS, runtime.GOARCH, getConfig().CLIVersion)},
		"X-Step-Client":         {"stepcode-cli"},
		"X-Step-Client-Version": {getConfig().AppVersion},
	}
	plan.HTTP = pluginapi.HTTPRequest{Method: "POST", URL: spec.openAIBase() + "/messages", Headers: headers, Body: body}
	plan.Credential = c
	plan.Model = model
	return plan, nil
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
		return pluginapi.ExecutorResponse{}, pluginabi.NewError(pluginabi.ErrorCodeTransientTransport, "StepCode upstream transport failed", http.StatusBadGateway)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if len(resp.Body) > maxExecutorBodyBytes {
			return pluginapi.ExecutorResponse{}, pluginabi.NewError("upstream_error", "StepCode returned an excessive error response", http.StatusBadGateway)
		}
		return pluginapi.ExecutorResponse{}, classifyFailure(resp.StatusCode, resp.Headers, resp.Body)
	}
	if len(resp.Body) > maxExecutorBodyBytes {
		return pluginapi.ExecutorResponse{}, pluginabi.NewError("upstream_error", "StepCode returned an excessive response", http.StatusBadGateway)
	}
	if failure := classifySuccessBody(resp.Body); failure != nil {
		return pluginapi.ExecutorResponse{}, failure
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

func closeStream(id string, failure *pluginabi.Error) {
	payload := map[string]any{"stream_id": id}
	if failure != nil {
		payload["error_detail"] = failure
		payload["error"] = failure.Message
	}
	_ = hostRPC("host.stream.close", payload, nil)
}

func executeStream(req pluginapi.ExecutorRequest, callbackID, streamID string, sender httpSender) (map[string]any, error) {
	if streamID == "" {
		return nil, pluginabi.NewError(pluginabi.ErrorCodeRequestScoped, "stream ID is required", http.StatusBadRequest)
	}
	release, err := acquireCredential(req.AuthID, req.StorageJSON)
	if err != nil {
		return nil, pluginabi.NewError("invalid_auth", "invalid StepCode credential", http.StatusUnauthorized)
	}
	transferred := false
	defer func() {
		if !transferred {
			release()
		}
	}()
	plan, err := prepareRequest(req, sender)
	if err != nil {
		return nil, err
	}
	response, err := openUpstreamStream(plan, callbackID)
	if err != nil {
		return nil, pluginabi.NewError(pluginabi.ErrorCodeTransientTransport, "StepCode upstream stream failed", http.StatusBadGateway)
	}
	if response.StreamID == "" {
		return nil, pluginabi.NewError(pluginabi.ErrorCodeTransientTransport, "StepCode upstream stream is unavailable", http.StatusBadGateway)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		body, _ := readWholeStream(response.StreamID)
		return nil, classifyFailure(response.StatusCode, response.Headers, body)
	}
	go pumpStream(response.StreamID, streamID, dataFramedChunks(req), release)
	transferred = true
	headers := http.Header{}
	if value := response.Headers.Get("Content-Type"); value != "" {
		headers.Set("Content-Type", value)
	}
	if value := response.Headers.Get("Retry-After"); value != "" {
		headers.Set("Retry-After", value)
	}
	return map[string]any{"headers": headers}, nil
}

func pumpStream(source, target string, dataOnly bool, release func()) {
	pumpStreamWith(streamPump{read: readHostStream, emit: emitStreamChunk, closeSource: closeHostStream, closeTarget: closeStream}, source, target, dataOnly, release)
}

type streamPump struct {
	read        func(string) (hostReadResponse, error)
	emit        func(string, []byte) error
	closeSource func(string)
	closeTarget func(string, *pluginabi.Error)
}

func pumpStreamWith(pump streamPump, source, target string, dataOnly bool, release func()) {
	defer release()
	defer pump.closeSource(source)
	closed := false
	finish := func(failure *pluginabi.Error) {
		if closed {
			return
		}
		closed = true
		pump.closeTarget(target, failure)
	}
	defer func() {
		if recover() != nil {
			finish(pluginabi.NewError("upstream_error", "StepCode stream pump failed", http.StatusBadGateway))
		}
	}()
	framer := streamFramer{dataOnly: dataOnly}
	emptyReads := 0
	emit := func(payload []byte) bool {
		if len(payload) == 0 {
			return true
		}
		return pump.emit(target, payload) == nil
	}
	for {
		chunk, err := pump.read(source)
		if err != nil {
			finish(streamReadFailure())
			return
		}
		if chunk.Error != "" {
			finish(streamReadFailure())
			return
		}
		if len(chunk.Payload) == 0 && !chunk.Done {
			emptyReads++
			if emptyReads >= maxEmptyStreamReads {
				finish(streamReadFailure())
				return
			}
			continue
		}
		emptyReads = 0
		for _, frame := range framer.next(chunk.Payload) {
			if !emit(frame) {
				finish(pluginabi.NewError(pluginabi.ErrorCodeConnectionLifecycle, "StepCode stream connection closed", http.StatusBadGateway))
				return
			}
		}
		if framer.failure != nil {
			finish(framer.failure)
			return
		}
		if chunk.Done {
			for _, frame := range framer.flush() {
				if !emit(frame) {
					finish(pluginabi.NewError(pluginabi.ErrorCodeConnectionLifecycle, "StepCode stream connection closed", http.StatusBadGateway))
					return
				}
			}
			if framer.failure != nil {
				finish(framer.failure)
				return
			}
			if !framer.sawData {
				finish(pluginabi.NewError("upstream_error", "StepCode returned an empty stream", http.StatusBadGateway))
				return
			}
			if !framer.completed {
				finish(pluginabi.NewError(pluginabi.ErrorCodeStreamTruncated, "StepCode stream ended before completion", http.StatusBadGateway))
				return
			}
			finish(nil)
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
		if chunk.Error != "" {
			return nil, errors.New("upstream stream read failed")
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

func classifyFailure(status int, headers http.Header, _ []byte) error {
	switch status {
	case http.StatusUnauthorized:
		return pluginabi.NewError("invalid_auth", "StepCode credential was rejected; sign in again", status)
	case http.StatusForbidden:
		return pluginabi.NewError("forbidden", "StepCode denied this request", status)
	case http.StatusPaymentRequired:
		return pluginabi.NewError("payment_required", "StepCode requires payment for this request", status)
	case http.StatusRequestTimeout:
		err := pluginabi.NewError("upstream_error", "StepCode request timed out", status)
		err.RetryAfterSeconds = retryAfterSeconds(headers)
		return err
	case http.StatusTooManyRequests:
		err := pluginabi.NewError(pluginabi.ErrorCodeTransientRateLimit, "StepCode is limiting this request", status)
		err.RetryAfterSeconds = retryAfterSeconds(headers)
		return err
	case http.StatusNotFound:
		return pluginabi.NewError("not_found", "StepCode resource was not found", status)
	default:
		if status >= 500 {
			err := pluginabi.NewError("upstream_error", "StepCode upstream failed", status)
			err.RetryAfterSeconds = retryAfterSeconds(headers)
			return err
		}
		return pluginabi.NewError(pluginabi.ErrorCodeRequestScoped, "StepCode rejected the request", status)
	}
}

func classifySuccessBody(body []byte) error {
	var envelope struct {
		Type    string          `json:"type"`
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return pluginabi.NewError("upstream_error", "StepCode returned an invalid response", http.StatusBadGateway)
	}
	if strings.TrimSpace(envelope.Type) == "" {
		return pluginabi.NewError("upstream_error", "StepCode returned an invalid response", http.StatusBadGateway)
	}
	errorValue := bytes.TrimSpace(envelope.Error)
	if strings.EqualFold(envelope.Type, "error") || (len(errorValue) > 0 && !bytes.Equal(errorValue, []byte("null"))) {
		return classifyStreamError("error", body)
	}
	return nil
}

func retryAfterSeconds(headers http.Header) int {
	value := strings.TrimSpace(headers.Get("Retry-After"))
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		if seconds > 3600 {
			return 3600
		}
		return seconds
	}
	if at, err := http.ParseTime(value); err == nil {
		wait := int(time.Until(at).Seconds())
		if time.Until(at) > time.Duration(wait)*time.Second {
			wait++
		}
		if wait > 0 {
			if wait > 3600 {
				return 3600
			}
			return wait
		}
	}
	return 0
}

func streamReadFailure() *pluginabi.Error {
	return pluginabi.NewError(pluginabi.ErrorCodeStreamTruncated, "StepCode upstream stream failed", http.StatusBadGateway)
}

func countTokens(req pluginapi.ExecutorRequest) (pluginapi.ExecutorResponse, error) {
	return pluginapi.ExecutorResponse{}, pluginabi.NewError(pluginabi.ErrorCodeNotImplemented, "StepCode provides no verified token-count endpoint", http.StatusNotImplemented)
}
