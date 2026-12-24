package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestReadyLoginResultExpires(t *testing.T) {
	cleanupState()
	t.Cleanup(cleanupState)
	expires := time.Now().Add(10 * time.Minute).Unix()
	sender := fakeSender{do: func(req pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		if req.Method == http.MethodPost {
			body, _ := json.Marshal(map[string]any{"status": 0, "flow_id": "flow-123", "poll_interval_sec": 1, "expires_at": expires})
			return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
		}
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"status":0,"state":"ready","credential":{"api_key":"synthetic-key"}}`)}, nil
	}}
	started, err := startLogin(pluginapi.AuthLoginStartRequest{Provider: sitePlan}, sender)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pollLogin(pluginapi.AuthLoginPollRequest{State: started.State}, sender); err != nil {
		t.Fatal(err)
	}
	loginFlows.Lock()
	flow := loginFlows.items[started.State]
	flow.CompletedAt = time.Now().Add(-loginResultTTL - time.Second)
	loginFlows.items[started.State] = flow
	loginFlows.Unlock()
	if _, err := pollLogin(pluginapi.AuthLoginPollRequest{State: started.State}, sender); err == nil {
		t.Fatal("expired ready result was returned")
	}
	loginFlows.Lock()
	_, exists := loginFlows.items[started.State]
	loginFlows.Unlock()
	if exists {
		t.Fatal("expired ready result remained in memory")
	}
}

func TestParsedCredentialSchedulesInitialRefresh(t *testing.T) {
	raw := []byte(`{"type":"stepcode","access":"synthetic-key","profile":"step_plan","login":{"accessToken":"access","refreshToken":"refresh","deviceId":"device","appId":"app","expiresIn":1800}}`)
	response := parseAuth(pluginapi.AuthParseRequest{Provider: credentialProvider, RawJSON: raw})
	if !response.Handled || !response.Auth.NextRefreshAfter.After(time.Now()) {
		t.Fatalf("initial refresh was not scheduled: %#v", response.Auth)
	}
}

func TestQuotaPreservesSmallFractionsAndRejectsInvalidValues(t *testing.T) {
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		body := []byte(`{"schema_version":1,"quota":{"credit_buckets":[{"type":"gift","total":"0.004","remaining":"0.004"}]}}`)
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}}
	response, err := quotaFetch(pluginapi.QuotaFetchRequest{StorageJSON: syntheticCredential()}, sender)
	if err != nil {
		t.Fatal(err)
	}
	if got := response.Groups[0].Buckets[0].Description; got != "0.004 / 0.004 credits left" {
		t.Fatalf("fraction description = %q", got)
	}
	invalid := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"schema_version":1,"quota":{"credit_buckets":[{"type":"gift","total":"nope","remaining":"1"}]}}`)}, nil
	}}
	if _, err := quotaFetch(pluginapi.QuotaFetchRequest{StorageJSON: syntheticCredential()}, invalid); err == nil {
		t.Fatal("invalid credit value was accepted")
	}
}

func TestQuotaLabelsStripUnicodeControlsAndSkipEmptyWindows(t *testing.T) {
	label := "\u202egift\u2066"
	raw, _ := json.Marshal(map[string]any{"schema_version": 1, "quota": map[string]any{
		"credit_buckets": []any{map[string]any{"type": label, "total": "1", "remaining": "1"}},
		"windows":        []any{map[string]any{"id": "\u202e\u2066", "used_percent": 10}},
	}})
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: raw}, nil
	}}
	response, err := quotaFetch(pluginapi.QuotaFetchRequest{StorageJSON: syntheticCredential()}, sender)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Groups[0].Buckets) != 1 || response.Groups[0].Buckets[0].Window != "gift" {
		t.Fatalf("quota buckets = %#v", response.Groups[0].Buckets)
	}
}

func TestConfigurationIsStrictAndNormalized(t *testing.T) {
	for _, raw := range []string{
		"unknown_field: true\n",
		"max_concurrency: 1.5\n",
		"max_concurrency: 2\n---\nmax_concurrency: 3\n",
		"app_version: 1..2\n",
	} {
		if err := configure([]byte(raw)); err == nil {
			t.Fatalf("invalid configuration was accepted: %q", raw)
		}
	}
	if err := configure([]byte("site: STEP_PLAN_OVERSEA\n")); err != nil {
		t.Fatal(err)
	}
	if got := getConfig().Site; got != sitePlanOversea {
		t.Fatalf("normalized site = %q", got)
	}
	_ = configure(nil)
}

func TestLimiterWaiterKeepsSingleEntry(t *testing.T) {
	if err := configure([]byte("max_concurrency: 1\n")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = configure(nil); cleanupState() })
	first, err := acquireCredential("waiter-key", syntheticCredential())
	if err != nil {
		t.Fatal(err)
	}
	acquired := make(chan struct{})
	go func() {
		second, err := acquireCredential("waiter-key", syntheticCredential())
		if err == nil {
			second()
		}
		close(acquired)
	}()
	deadline := time.Now().Add(time.Second)
	for {
		limiterState.Lock()
		entry := limiterState.items["waiter-key"]
		waiting := entry != nil && entry.waiters == 1
		limiterState.Unlock()
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			first()
			t.Fatal("second request did not wait")
		}
		runtime.Gosched()
	}
	first()
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("waiter was not released")
	}
	limiterState.Lock()
	entry := limiterState.items["waiter-key"]
	active := 0
	if entry != nil {
		active = entry.active
	}
	limiterState.Unlock()
	if active != 0 {
		t.Fatalf("limiter entry active = %d", active)
	}
}

func TestModelCacheCleanupGenerationIsolation(t *testing.T) {
	cleanupState()
	t.Cleanup(cleanupState)
	entered := make(chan struct{})
	release := make(chan struct{})
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		close(entered)
		<-release
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"data":[{"id":"step-live","model_type":"大语言模型"}]}`)}, nil
	}}
	result := make(chan error, 1)
	go func() {
		c := credential{Type: credentialProvider, Access: "generation-key", Profile: sitePlan}
		_, err := fetchModels(sender, c, true)
		result <- err
	}()
	<-entered
	cleanupState()
	close(release)
	if err := <-result; err == nil {
		t.Fatal("reset model flight was accepted")
	}
	modelCache.Lock()
	size := len(modelCache.items)
	modelCache.Unlock()
	if size != 0 {
		t.Fatalf("reset cache size = %d", size)
	}
}

func TestModelCacheRefreshDoesNotEvictAnotherEntry(t *testing.T) {
	cleanupState()
	t.Cleanup(cleanupState)
	modelCache.Lock()
	modelCache.items = map[string]modelCacheEntry{}
	modelCache.flights = map[string]chan struct{}{}
	modelCache.attempts = map[string]time.Time{}
	for i := 0; i < maxModelCacheEntries-1; i++ {
		key := fmt.Sprintf("key-%d", i)
		modelCache.items[key] = modelCacheEntry{At: time.Now(), Models: []stepModel{{ID: key}}}
	}
	modelCache.Unlock()
	c := credential{Type: credentialProvider, Access: "refresh-existing", Profile: sitePlan}
	key := modelKey(c)
	modelCache.Lock()
	modelCache.items[key] = modelCacheEntry{At: time.Now().Add(-time.Minute), Models: []stepModel{{ID: "old"}}}
	modelCache.Unlock()
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"data":[{"id":"new","model_type":"大语言模型"}]}`)}, nil
	}}
	if _, err := fetchModels(sender, c, true); err != nil {
		t.Fatal(err)
	}
	modelCache.Lock()
	size := len(modelCache.items)
	_, sentinel := modelCache.items["key-0"]
	modelCache.Unlock()
	if size != maxModelCacheEntries || !sentinel {
		t.Fatalf("cache size=%d sentinel=%t", size, sentinel)
	}
}

func TestModelEffortsAreUniqueAndOutputIsNonnegative(t *testing.T) {
	models, err := parseStepModels([]byte(`{"data":[{"id":"step-5","model_type":"大语言模型","max_output_tokens":-1,"reasoning_effort_support_list":["low","low","HIGH"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].Output != 0 || len(models[0].Efforts) != 2 || models[0].Efforts[1] != "high" {
		t.Fatalf("models = %+v", models)
	}
}

func TestSSEMultilineDataAndErrorMatrix(t *testing.T) {
	framer := streamFramer{dataOnly: true}
	frames := framer.next([]byte("data: {\"type\":\"message\",\ndata: \"content\":[]}\n\n"))
	if len(frames) != 1 || string(frames[0]) != "data: {\"type\":\"message\",\ndata: \"content\":[]}\n\n" {
		t.Fatalf("multiline frame = %q", frames)
	}
	for _, input := range []string{
		"event: error\ndata:\n\n",
		"data: {\"error\":{\"type\":\"not_found_error\"}}\n\n",
		"event: ERROR\rdata: {\"type\":\"ERROR\",\"error\":{\"type\":\"RATE_LIMIT_ERROR\"}}\r\r",
	} {
		raw := streamFramer{}
		raw.next([]byte(input))
		raw.flush()
		if raw.failure == nil {
			t.Fatalf("error event was not classified: %q", input)
		}
	}
}

func TestMessagesPathMatchingIsExact(t *testing.T) {
	for _, path := range []string{"/v1/messages", "/v8/messages", "/v1/messages?x=1", "/v1/messages/"} {
		if dataFramedChunks(pluginapi.ExecutorRequest{Metadata: map[string]any{"request_path": path}}) {
			t.Fatalf("native Messages path was converted: %q", path)
		}
	}
	for _, path := range []string{"/v1/messages-not-native", "/v1/messagesfoo", "/v1/chat/completions"} {
		if !dataFramedChunks(pluginapi.ExecutorRequest{Metadata: map[string]any{"request_path": path}}) {
			t.Fatalf("non-Messages path was treated as native: %q", path)
		}
	}
	if dataFramedChunks(pluginapi.ExecutorRequest{Format: "anthropic"}) {
		t.Fatal("Anthropic format without a path was converted")
	}
}

func TestPumpStreamLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name    string
		chunks  []hostReadResponse
		emitErr error
		code    string
	}{
		{name: "success", chunks: []hostReadResponse{{Payload: []byte("data: {\"type\":\"message_start\"}\n\n")}, {Payload: []byte("data: {\"type\":\"message_stop\"}\n\n"), Done: true}}},
		{name: "truncated", chunks: []hostReadResponse{{Payload: []byte("data: {\"type\":\"message_start\"}\n\n"), Done: true}}, code: pluginabi.ErrorCodeStreamTruncated},
		{name: "emit failure", chunks: []hostReadResponse{{Payload: []byte("data: {\"type\":\"message_start\"}\n\n")}}, emitErr: errors.New("synthetic emit failure"), code: pluginabi.ErrorCodeConnectionLifecycle},
		{name: "whitespace error", chunks: []hostReadResponse{{Error: " ", Done: true}}, code: pluginabi.ErrorCodeStreamTruncated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			index := 0
			closed := make(chan *pluginabi.Error, 1)
			sourceClosed := false
			released := false
			pump := streamPump{
				read: func(string) (hostReadResponse, error) {
					if index >= len(tc.chunks) {
						return hostReadResponse{Done: true}, nil
					}
					chunk := tc.chunks[index]
					index++
					return chunk, nil
				},
				emit:        func(string, []byte) error { return tc.emitErr },
				closeSource: func(string) { sourceClosed = true },
				closeTarget: func(_ string, failure *pluginabi.Error) { closed <- failure },
			}
			pumpStreamWith(pump, "source", "target", true, func() { released = true })
			failure := <-closed
			if tc.code == "" && failure != nil {
				t.Fatalf("unexpected failure: %#v", failure)
			}
			if tc.code != "" && (failure == nil || failure.Code != tc.code) {
				t.Fatalf("failure = %#v, want code %q", failure, tc.code)
			}
			if !sourceClosed || !released {
				t.Fatalf("sourceClosed=%t released=%t", sourceClosed, released)
			}
		})
	}
}

func TestNonStreamingRejectsInvalidAndOversizedResponses(t *testing.T) {
	cleanupState()
	t.Cleanup(cleanupState)
	for _, body := range [][]byte{[]byte("<html>error</html>"), []byte(""), bytes.Repeat([]byte("x"), maxExecutorBodyBytes+1)} {
		calls := 0
		sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
			calls++
			if calls == 1 {
				return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"data":[{"id":"step-5","model_type":"大语言模型"}]}`)}, nil
			}
			return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
		}}
		_, err := execute(pluginapi.ExecutorRequest{Model: "step-5", StorageJSON: syntheticCredential(), Payload: []byte(`{"max_tokens":8,"messages":[{"role":"user","content":"ping"}]}`)}, sender)
		if err == nil {
			t.Fatalf("invalid response accepted: %.40q", body)
		}
	}
}

func TestRefreshRotatesTokenAndMapsInvalidCredential(t *testing.T) {
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"accessToken":{"raw":"new-access","mode":2,"duration":1800},"refreshToken":{"raw":"new-refresh"}}`)}, nil
	}}
	response, err := refreshCredential(pluginapi.AuthRefreshRequest{StorageJSON: []byte(`{"type":"stepcode","access":"synthetic-key","profile":"step_plan","login":{"accessToken":"old-access","refreshToken":"old-refresh","deviceId":"device","appId":"app","expiresIn":1800}}`)}, sender)
	if err != nil {
		t.Fatal(err)
	}
	var saved credential
	if err := json.Unmarshal(response.Auth.StorageJSON, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Login.RefreshToken != "new-refresh" {
		t.Fatalf("refresh token = %q", saved.Login.RefreshToken)
	}
	_, err = refreshCredential(pluginapi.AuthRefreshRequest{StorageJSON: []byte(`{"type":"stepcode","access":""}`)}, sender)
	var pluginErr *pluginabi.Error
	if !errors.As(err, &pluginErr) || pluginErr.Code != "invalid_auth" || pluginErr.HTTPStatus != http.StatusUnauthorized {
		t.Fatalf("invalid credential error = %v", err)
	}
}

func TestModelsForAuthUsesLiveListAndFallbackOnlyOnFailure(t *testing.T) {
	cleanupState()
	t.Cleanup(cleanupState)
	empty := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"data":[]}`)}, nil
	}}
	response, err := modelsForAuth(pluginapi.AuthModelRequest{StorageJSON: syntheticCredential()}, empty)
	if err != nil || len(response.Models) != 0 {
		t.Fatalf("empty live response = %#v, %v", response, err)
	}
	failure := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{}, errors.New("synthetic outage")
	}}
	fallbackRaw := []byte(`{"type":"stepcode","access":"fallback-key","profile":"step_plan"}`)
	response, err = modelsForAuth(pluginapi.AuthModelRequest{StorageJSON: fallbackRaw}, failure)
	if err != nil || len(response.Models) == 0 {
		t.Fatalf("fallback response = %#v, %v", response, err)
	}
}

func TestOverseaCredentialUsesOverseaHost(t *testing.T) {
	cleanupState()
	t.Cleanup(cleanupState)
	sender := fakeSender{do: func(req pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		if !strings.HasPrefix(req.URL, "https://api.stepfun.ai/") {
			t.Fatalf("oversea URL = %q", req.URL)
		}
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"data":[{"id":"step-5","model_type":"大语言模型"}]}`)}, nil
	}}
	raw := []byte(`{"type":"stepcode","access":"synthetic-key","profile":"step_plan_oversea"}`)
	if _, err := modelsForAuth(pluginapi.AuthModelRequest{StorageJSON: raw}, sender); err != nil {
		t.Fatal(err)
	}
}

func TestSSEFrameSizeBoundary(t *testing.T) {
	for _, delta := range []int{-1, 0, 1} {
		payload := strings.Repeat("x", maxSSEFrameBytes-len("data: \n\n")+delta)
		framer := streamFramer{dataOnly: true}
		frames := framer.next([]byte("data: " + payload + "\n\n"))
		if delta <= 0 {
			if framer.failure != nil || len(frames) != 1 {
				t.Fatalf("delta %d: frames=%d failure=%#v", delta, len(frames), framer.failure)
			}
		} else if framer.failure == nil || framer.failure.HTTPStatus != http.StatusBadGateway {
			t.Fatalf("delta %d: failure=%#v", delta, framer.failure)
		}
	}
}

func TestSuccessErrorTypeIsCaseInsensitive(t *testing.T) {
	err := classifySuccessBody([]byte(`{"type":"ERROR","error":{"type":"invalid_request_error"}}`))
	var pluginErr *pluginabi.Error
	if !errors.As(err, &pluginErr) || pluginErr.Code != pluginabi.ErrorCodeRequestScoped {
		t.Fatalf("success envelope error = %v", err)
	}
}

func TestShortLoginTTLSchedulesBeforeExpiry(t *testing.T) {
	now := time.Now()
	next := nextRefreshTime(credential{Login: &loginState{ExpiresIn: 30}})
	if !next.After(now) || next.After(now.Add(30*time.Second)) {
		t.Fatalf("short TTL refresh = %v", next)
	}
}

func TestImportedCredentialUsesRemainingLifetime(t *testing.T) {
	now := time.Now()
	next := nextRefreshTime(credential{Expires: now.Add(60 * time.Second).Unix(), Login: &loginState{ExpiresIn: 1800}})
	if !next.After(now) || next.After(now.Add(60*time.Second)) {
		t.Fatalf("imported credential refresh = %v", next)
	}
}

func TestHostResultPresenceRejectsNull(t *testing.T) {
	if hostResultPresent(nil) || hostResultPresent(json.RawMessage("null")) || hostResultPresent(json.RawMessage(" \n\t")) {
		t.Fatal("empty host result was accepted")
	}
	if !hostResultPresent(json.RawMessage(`{"done":true}`)) {
		t.Fatal("valid host result was rejected")
	}
}

func TestPumpPanicAndEmptyReadsCloseTarget(t *testing.T) {
	for _, tc := range []struct {
		name string
		read func(string) (hostReadResponse, error)
	}{
		{name: "panic", read: func(string) (hostReadResponse, error) { panic("synthetic panic") }},
		{name: "empty reads", read: func(string) (hostReadResponse, error) { return hostReadResponse{}, nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			closed := make(chan *pluginabi.Error, 1)
			pump := streamPump{
				read:        tc.read,
				emit:        func(string, []byte) error { return nil },
				closeSource: func(string) {},
				closeTarget: func(_ string, failure *pluginabi.Error) { closed <- failure },
			}
			pumpStreamWith(pump, "source", "target", true, func() {})
			if failure := <-closed; failure == nil {
				t.Fatal("target stream was not closed with an error")
			}
		})
	}
}

func TestRetryAfterHTTPDateAndQuotaForbidden(t *testing.T) {
	header := http.Header{"Retry-After": []string{time.Now().Add(7900 * time.Millisecond).UTC().Format(http.TimeFormat)}}
	err := classifyFailure(http.StatusServiceUnavailable, header, nil)
	var pluginErr *pluginabi.Error
	if !errors.As(err, &pluginErr) || pluginErr.RetryAfterSeconds < 7 || pluginErr.RetryAfterSeconds > 8 {
		t.Fatalf("retry after error = %#v", err)
	}
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{StatusCode: http.StatusForbidden, Body: []byte(`{"message":"denied"}`)}, nil
	}}
	_, err = quotaFetch(pluginapi.QuotaFetchRequest{StorageJSON: syntheticCredential()}, sender)
	if !errors.As(err, &pluginErr) || pluginErr.Code != "forbidden" || pluginErr.HTTPStatus != http.StatusForbidden {
		t.Fatalf("quota forbidden error = %v", err)
	}
}
