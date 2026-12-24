package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type fakeSender struct {
	do func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error)
}

func (f fakeSender) Do(req pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
	return f.do(req)
}

func syntheticCredential() []byte {
	return []byte(`{"type":"stepcode","access":"synthetic-key","refresh":"step-static-credential","expires":9223372036854775807,"profile":"step_plan","uid":"123"}`)
}

func TestParseStepModelsFiltersNonChat(t *testing.T) {
	raw := []byte(`{"data":[{"id":"step-5","model_type":"大语言模型","max_input_tokens":1024000,"max_output_tokens":64000,"enable_reason":true,"enable_vision_input":true,"reasoning_effort_support_list":["low","high"]},{"id":"stepaudio-tts","model_type":"语音合成"}]}`)
	models, err := parseStepModels(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].ID != "step-5" || models[0].Context != 1024000 || !models[0].Images {
		t.Fatalf("unexpected models: %+v", models)
	}
}

func TestPrepareRequestUsesMessagesProtocol(t *testing.T) {
	req := pluginapi.ExecutorRequest{
		Model:       "step-5",
		StorageJSON: syntheticCredential(),
		Payload:     []byte(`{"model":"step-5","max_tokens":64,"messages":[{"role":"user","content":"ping"}]}`),
	}
	plan, err := prepareRequest(req, fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		body := []byte(`{"data":[{"id":"step-5","model_type":"大语言模型","max_input_tokens":1024000,"max_output_tokens":64000}]}`)
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(plan.HTTP.URL, "/step_plan/v1/messages") {
		t.Fatalf("upstream URL = %q", plan.HTTP.URL)
	}
	if got := plan.HTTP.Headers.Get("Anthropic-Version"); got != "2023-06-01" {
		t.Fatalf("Anthropic-Version = %q", got)
	}
	var body map[string]any
	if err := json.Unmarshal(plan.HTTP.Body, &body); err != nil {
		t.Fatal(err)
	}
	if body["model"] != "step-5" || body["max_tokens"] != float64(64) || body["stream"] != false {
		t.Fatalf("Messages body = %#v", body)
	}
}

func TestParseStepModelsIncludesStepExplore(t *testing.T) {
	models, err := parseStepModels([]byte(`{"data":[{"id":"step-explore","model_type":"探索模型","max_input_tokens":1048576,"max_output_tokens":64000,"enable_reason":true}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].ID != "step-explore" || models[0].Context != 1048576 {
		t.Fatalf("Step Explore model = %+v", models)
	}
}

func TestParseAuthAcceptsStepCodeWrapper(t *testing.T) {
	raw := []byte(`{"step":{"type":"oauth","access":"synthetic-key","refresh":"step-static-credential","expires":9223372036854775807,"profile":"step_plan","uid":"123"}}`)
	response := parseAuth(pluginapi.AuthParseRequest{RawJSON: raw, FileName: "stepcode.json"})
	if !response.Handled || response.Auth.Provider != credentialProvider {
		t.Fatalf("parse response = %+v", response)
	}
	var c credential
	if err := json.Unmarshal(response.Auth.StorageJSON, &c); err != nil {
		t.Fatal(err)
	}
	if c.Access != "synthetic-key" || c.Profile != sitePlan || c.Type != credentialProvider {
		t.Fatalf("credential = %+v", c)
	}
}

func TestRegistrationDeclaresOAuthExecutorAndQuota(t *testing.T) {
	value, err := handleMethod("plugin.register", nil)
	if err != nil {
		t.Fatal(err)
	}
	registration := value.(map[string]any)
	capabilities := registration["capabilities"].(map[string]any)
	for _, key := range []string{"auth_provider", "model_provider", "executor", "quota_provider", "management_api"} {
		if capabilities[key] != true {
			t.Fatalf("capability %s = %#v", key, capabilities[key])
		}
	}
	if got := capabilities["executor_input_formats"].([]string); len(got) != 1 || got[0] != "anthropic" {
		t.Fatalf("executor input formats = %#v", got)
	}
	if got := capabilities["executor_output_formats"].([]string); len(got) != 1 || got[0] != "anthropic" {
		t.Fatalf("executor output formats = %#v", got)
	}
	metadata := registration["metadata"].(pluginapi.Metadata)
	for _, field := range metadata.ConfigFields {
		if field.Name == "stepcode_auth_path" {
			t.Fatal("unused stepcode_auth_path remains advertised")
		}
	}
}

func TestModelMetadataUsesChatGenerationMethod(t *testing.T) {
	info := modelInfo(stepModel{ID: "step-5", Name: "Step 5", Context: 1024000, Output: 64000})
	if len(info.SupportedGenerationMethods) != 1 || info.SupportedGenerationMethods[0] != "chat" {
		t.Fatalf("generation methods = %#v", info.SupportedGenerationMethods)
	}
	if info.MaxCompletionTokens != 64000 || info.OutputTokenLimit != 64000 || !info.UserDefined {
		t.Fatalf("model metadata = %+v", info)
	}
}

func TestStartLoginUsesServerDeadlineAndRejectsEnvelopeFailure(t *testing.T) {
	expires := time.Now().Add(10 * time.Minute).Unix()
	sender := fakeSender{do: func(req pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		if req.Method != http.MethodPost || !strings.HasSuffix(req.URL, "/api/stdhttp/v1/cli-login/init") {
			t.Fatalf("login request = %s %s", req.Method, req.URL)
		}
		body, _ := json.Marshal(map[string]any{"status": 0, "flow_id": "flow-123", "poll_interval_sec": 1, "expires_at": expires})
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}}
	response, err := startLogin(pluginapi.AuthLoginStartRequest{Provider: sitePlan}, sender)
	if err != nil {
		t.Fatal(err)
	}
	if !response.ExpiresAt.Equal(time.Unix(expires, 0).UTC()) || response.State == "" {
		t.Fatalf("login response = %+v", response)
	}
	cleanupState()

	sender = fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"status":1,"desc":"denied"}`)}, nil
	}}
	if _, err = startLogin(pluginapi.AuthLoginStartRequest{Provider: sitePlan}, sender); err == nil {
		t.Fatal("login init envelope failure was accepted")
	}
}

func TestQuotaMapsWindowsAndPreservesLargeCredits(t *testing.T) {
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		body := []byte(`{"schema_version":1,"plan":{"name":"Pro"},"quota":{"credit_buckets":[{"type":"subscription","total":"9007199254740993","remaining":"9007199254740992"}],"windows":[{"id":"five_hour","limited":true,"used_percent":25,"resets_at_ms":1893456000000}]}}`)
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}}
	response, err := quotaFetch(pluginapi.QuotaFetchRequest{StorageJSON: syntheticCredential()}, sender)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Groups) != 1 || len(response.Groups[0].Buckets) != 2 {
		t.Fatalf("quota groups = %+v", response.Groups)
	}
	if got := response.Groups[0].Buckets[0].Description; got != "9007199254740992 / 9007199254740993 credits left" {
		t.Fatalf("credit description = %q", got)
	}
	if got := response.Groups[0].Buckets[1]; got.Window != "five_hour" || got.RemainingFraction != 0.75 {
		t.Fatalf("window bucket = %+v", got)
	}
}

func TestQuotaMapsGiftedBucket(t *testing.T) {
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		body := []byte(`{"schema_version":1,"plan":{"name":"Flash Pro Gift"},"quota":{"allowed":true,"windows":[],"credit_buckets":[{"type":"gift","total":"400000000","remaining":"300000000","used_percent":25}]}}`)
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}}
	response, err := quotaFetch(pluginapi.QuotaFetchRequest{StorageJSON: syntheticCredential()}, sender)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Groups) != 1 || len(response.Groups[0].Buckets) != 1 {
		t.Fatalf("quota groups = %+v", response.Groups)
	}
	bucket := response.Groups[0].Buckets[0]
	if bucket.Window != "gift" || bucket.RemainingFraction != 0.75 || bucket.Description != "300000000 / 400000000 credits left" {
		t.Fatalf("gifted bucket = %+v", bucket)
	}
}

func TestStreamFramerRebuildsOneDataEventPerUpstreamEvent(t *testing.T) {
	framer := streamFramer{dataOnly: true}
	var frames [][]byte
	frames = append(frames, framer.next([]byte("event: message_start\ndata: {\"type\":\"message_start\"}\n\n"))...)
	frames = append(frames, framer.next([]byte("event: content_block_delta\ndata: {\"type\":\"content_b"))...)
	frames = append(frames, framer.next([]byte("lock_delta\"}\n\n"))...)
	if len(frames) != 2 {
		t.Fatalf("frames = %d, want 2: %q", len(frames), frames)
	}
	if got := string(frames[0]); got != "data: {\"type\":\"message_start\"}\n\n" {
		t.Fatalf("first frame = %q", got)
	}
	if got := string(frames[1]); got != "data: {\"type\":\"content_block_delta\"}\n\n" {
		t.Fatalf("second frame = %q", got)
	}
	for _, frame := range frames {
		if !strings.HasPrefix(string(frame), "data: ") {
			t.Fatalf("frame does not start with a data prefix: %q", frame)
		}
	}
}

func TestStreamFramerRawModeForwardsUpstreamBytesUnchanged(t *testing.T) {
	framer := streamFramer{}
	raw := []byte("event: message_start\ndata: {\"type\":\"message_start\"}\n\n")
	frames := framer.next(raw)
	if len(frames) != 1 || string(frames[0]) != string(raw) {
		t.Fatalf("raw frames = %q", frames)
	}
}

func TestDataFramedChunksFollowsClientProtocol(t *testing.T) {
	messages := pluginapi.ExecutorRequest{Metadata: map[string]any{"request_path": "/v1/messages"}}
	if dataFramedChunks(messages) {
		t.Fatal("a Messages client must consume the upstream SSE untouched")
	}
	openai := pluginapi.ExecutorRequest{Metadata: map[string]any{"request_path": "/v1/chat/completions"}}
	if !dataFramedChunks(openai) {
		t.Fatal("a non-Messages client needs data-framed chunks")
	}
	if dataFramedChunks(pluginapi.ExecutorRequest{}) {
		t.Fatal("a request without a recorded path defaults to native Messages framing")
	}
	if !dataFramedChunks(pluginapi.ExecutorRequest{Format: "openai"}) {
		t.Fatal("an OpenAI-formatted request without a path needs data-framed chunks")
	}
}

func TestCountTokensReportsUnsupported(t *testing.T) {
	_, err := countTokens(pluginapi.ExecutorRequest{Payload: []byte(`{"messages":[{"role":"user","content":"hello world"}]}`)})
	var pluginErr *pluginabi.Error
	if !errors.As(err, &pluginErr) || pluginErr.HTTPStatus != http.StatusNotImplemented {
		t.Fatalf("countTokens error = %v", err)
	}
}

func TestCredentialConcurrencyLimit(t *testing.T) {
	if err := configure([]byte("max_concurrency: 1\n")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = configure(nil); cleanupState() })
	release, err := acquireCredential("auth-1", syntheticCredential())
	if err != nil {
		t.Fatal(err)
	}
	acquired := make(chan struct{})
	go func() {
		second, err := acquireCredential("auth-1", syntheticCredential())
		if err == nil {
			second()
		}
		close(acquired)
	}()
	select {
	case <-acquired:
		t.Fatal("second credential request bypassed max_concurrency")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("credential request remained blocked after release")
	}
}

func TestInvalidProfileAndConfigurationAreRejected(t *testing.T) {
	raw := []byte(`{"type":"stepcode","access":"synthetic-key","profile":"unknown"}`)
	if _, err := readCredential(raw); err == nil {
		t.Fatal("invalid credential profile was accepted")
	}
	if err := configure([]byte("max_concurrency: 0\n")); err == nil {
		t.Fatal("invalid max_concurrency was accepted")
	}
	if err := configure([]byte("app_version: \"bad version\"\n")); err == nil {
		t.Fatal("invalid app_version was accepted")
	}
	_ = configure(nil)
}
