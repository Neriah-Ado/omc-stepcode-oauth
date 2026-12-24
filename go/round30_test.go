package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestSavedCredentialReloadRoundTrip(t *testing.T) {
	raw := []byte(`{"type":"stepcode","access":"synthetic-key","profile":"step_plan"}`)
	first := parseAuth(pluginapi.AuthParseRequest{Provider: credentialProvider, RawJSON: raw, FileName: "stepcode.json"})
	if !first.Handled {
		t.Fatal("saved credential was not handled")
	}
	second := parseAuth(pluginapi.AuthParseRequest{Provider: credentialProvider, RawJSON: first.Auth.StorageJSON, FileName: first.Auth.FileName})
	if !second.Handled || second.Auth.ID != first.Auth.ID {
		t.Fatalf("reload mismatch: first=%#v second=%#v", first.Auth, second.Auth)
	}
}

func TestLegacyCredentialUsesConfiguredProfile(t *testing.T) {
	if err := configure([]byte("site: step_plan_oversea\n")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = configure(nil) })
	response := parseAuth(pluginapi.AuthParseRequest{Provider: credentialProvider, RawJSON: []byte(`{"type":"stepcode","access":"synthetic-key"}`)})
	if !response.Handled || response.Auth.Metadata["profile"] != sitePlanOversea {
		t.Fatalf("parsed auth = %#v", response.Auth)
	}
}

func TestMetadataWhitelistDropsUnknownAndCaseVariants(t *testing.T) {
	raw := []byte(`{"type":"stepcode","access":"canonical-key","Access":"synthetic-secret","Refresh":"refresh-secret","Step":{"access":"nested-secret"},"secret_field":"hidden","note":"keep","priority":4}`)
	response := parseAuth(pluginapi.AuthParseRequest{Provider: credentialProvider, RawJSON: raw})
	if !response.Handled {
		t.Fatal("credential was not handled")
	}
	for _, key := range []string{"Access", "Refresh", "Step", "secret_field", "access", "refresh", "step"} {
		if _, exists := response.Auth.Metadata[key]; exists {
			t.Fatalf("metadata contains disallowed key %q", key)
		}
	}
	if response.Auth.Metadata["note"] != "keep" || response.Auth.Metadata["priority"] != float64(4) {
		t.Fatalf("management metadata was lost: %#v", response.Auth.Metadata)
	}
	if bytes.Contains(response.Auth.StorageJSON, []byte("secret_field")) || bytes.Contains(response.Auth.StorageJSON, []byte("nested-secret")) {
		t.Fatal("unknown sensitive fields were persisted")
	}
	if bytes.Contains(response.Auth.StorageJSON, []byte("synthetic-secret")) || bytes.Contains(response.Auth.StorageJSON, []byte("refresh-secret")) {
		t.Fatal("case-variant credential fields were persisted")
	}
	variantOnly := parseAuth(pluginapi.AuthParseRequest{Provider: credentialProvider, RawJSON: []byte(`{"type":"stepcode","Access":"synthetic-secret","profile":"step_plan"}`)})
	if variantOnly.Handled {
		t.Fatal("case-variant-only credential was handled")
	}
}

func TestLimiterNeverExceedsConfiguredConcurrency(t *testing.T) {
	if err := configure([]byte("max_concurrency: 3\n")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = configure(nil); cleanupState() })
	var active atomic.Int32
	var maximum atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := acquireCredential("concurrent-key", syntheticCredential())
			if err != nil {
				t.Error(err)
				return
			}
			current := active.Add(1)
			for {
				old := maximum.Load()
				if current <= old || maximum.CompareAndSwap(old, current) {
					break
				}
			}
			time.Sleep(time.Millisecond)
			active.Add(-1)
			release()
		}()
	}
	wg.Wait()
	if got := maximum.Load(); got == 0 || got > 3 {
		t.Fatalf("maximum concurrency = %d", got)
	}
}

func TestConfigAndLimiterPublishAtomically(t *testing.T) {
	t.Cleanup(func() { _ = configure(nil); cleanupState() })
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				limit := (i+j)%10 + 1
				if err := configure([]byte(fmt.Sprintf("max_concurrency: %d\n", limit))); err != nil {
					t.Error(err)
				}
			}
		}(i)
	}
	wg.Wait()
	if err := configure([]byte("max_concurrency: 4\n")); err != nil {
		t.Fatal(err)
	}
	limiterState.Lock()
	for key, entry := range limiterState.items {
		if entry.limit != 4 {
			t.Fatalf("limiter %q limit = %d", key, entry.limit)
		}
	}
	limiterState.Unlock()
	if got := getConfig().MaxConcurrency; got != 4 {
		t.Fatalf("config limit = %d", got)
	}
}

func TestSSELineEndingsAndChunkInvariance(t *testing.T) {
	inputs := []string{
		"event: message_start\ndata: {\"type\":\"message_start\"}\n\n",
		"event: message_start\r\ndata: {\"type\":\"message_start\"}\r\n\r\n",
		"event: message_start\rdata: {\"type\":\"message_start\"}\r\r",
		"event: message_start\r\ndata: {\"type\":\"message_start\"}\r\n\r",
	}
	for _, input := range inputs {
		t.Run(fmt.Sprintf("%q", input), func(t *testing.T) {
			whole := streamFramer{dataOnly: true}
			want := whole.next([]byte(input))
			want = append(want, whole.flush()...)
			if len(want) != 1 {
				t.Fatalf("whole frames = %q", want)
			}
			for split := 0; split <= len(input); split++ {
				framer := streamFramer{dataOnly: true}
				got := framer.next([]byte(input[:split]))
				got = append(got, framer.next([]byte(input[split:]))...)
				got = append(got, framer.flush()...)
				if framer.failure != nil || fmt.Sprint(got) != fmt.Sprint(want) {
					t.Fatalf("split %d frames = %q, failure = %#v", split, got, framer.failure)
				}
			}
			raw := streamFramer{}
			var rawOut [][]byte
			for i := 0; i < len(input); i++ {
				rawOut = append(rawOut, raw.next([]byte(input[i:i+1]))...)
			}
			rawOut = append(rawOut, raw.flush()...)
			if raw.failure != nil || string(bytes.Join(rawOut, nil)) != input {
				t.Fatalf("raw output = %q, failure = %#v", bytes.Join(rawOut, nil), raw.failure)
			}
		})
	}
}

func TestRawSSEErrorIsNotForwarded(t *testing.T) {
	framer := streamFramer{}
	frames := framer.next([]byte("event: error\rdata: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"private detail\"}}\r\r"))
	frames = append(frames, framer.flush()...)
	if len(frames) != 0 || framer.failure == nil || framer.failure.Code != pluginabi.ErrorCodeTransientRateLimit {
		t.Fatalf("frames = %q, failure = %#v", frames, framer.failure)
	}
	if strings.Contains(framer.failure.Message, "private detail") {
		t.Fatal("upstream detail leaked")
	}
}

func TestRawHeartbeatIsEmptyStream(t *testing.T) {
	framer := streamFramer{}
	frames := framer.next([]byte(": keepalive\r\r"))
	frames = append(frames, framer.flush()...)
	if len(frames) != 1 || framer.sawData || framer.failure != nil {
		t.Fatalf("frames = %q, sawData=%t failure=%#v", frames, framer.sawData, framer.failure)
	}
}

func TestOversizedSSEFrameFailsExplicitly(t *testing.T) {
	framer := streamFramer{dataOnly: true}
	framer.next(bytes.Repeat([]byte("x"), maxSSEFrameBytes+1))
	if framer.failure == nil || framer.failure.HTTPStatus != http.StatusBadGateway || framer.failure.Code != "upstream_error" {
		t.Fatalf("failure = %#v", framer.failure)
	}
	if len(framer.pending) != 0 {
		t.Fatalf("pending = %d", len(framer.pending))
	}
}

func TestForceModelRefreshBypassesRetryWindow(t *testing.T) {
	cleanupState()
	t.Cleanup(cleanupState)
	calls := 0
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		calls++
		id := "model-a"
		if calls > 1 {
			id = "model-b"
		}
		body := []byte(fmt.Sprintf(`{"data":[{"id":%q,"model_type":"大语言模型"}]}`, id))
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}}
	c := credential{Type: credentialProvider, Access: "force-key", Profile: sitePlan}
	if _, err := fetchModels(sender, c, false); err != nil {
		t.Fatal(err)
	}
	models, err := fetchModels(sender, c, true)
	if err != nil || calls != 2 || len(models) != 1 || models[0].ID != "model-b" {
		t.Fatalf("calls=%d models=%+v err=%v", calls, models, err)
	}
}

func TestStaleModelCacheNotUsedAfterRetention(t *testing.T) {
	cleanupState()
	t.Cleanup(cleanupState)
	c := credential{Type: credentialProvider, Access: "stale-key", Profile: sitePlan}
	modelCache.Lock()
	modelCache.items = map[string]modelCacheEntry{modelKey(c): {At: time.Now().Add(-modelCacheRetain - time.Minute), Models: []stepModel{{ID: "stale"}}}}
	modelCache.flights = map[string]chan struct{}{}
	modelCache.attempts = map[string]time.Time{modelKey(c): time.Now()}
	modelCache.Unlock()
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{}, errors.New("synthetic outage")
	}}
	if _, err := fetchModels(sender, c, false); err == nil {
		t.Fatal("expired stale cache was used")
	}
}

func TestRefreshCredentialUpdatesLoginState(t *testing.T) {
	sender := fakeSender{do: func(req pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		if !strings.Contains(req.Headers.Get("Cookie"), "old-access...refresh-token") {
			t.Fatalf("refresh cookie = %q", req.Headers.Get("Cookie"))
		}
		body := []byte(`{"accessToken":{"raw":"new-access","mode":2,"duration":1800}}`)
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}}
	response, err := refreshCredential(pluginapi.AuthRefreshRequest{StorageJSON: []byte(`{"type":"stepcode","access":"synthetic-key","profile":"step_plan","login":{"accessToken":"old-access","refreshToken":"refresh-token","deviceId":"device","appId":"app","expiresIn":1800}}`)}, sender)
	if err != nil {
		t.Fatal(err)
	}
	var saved credential
	if err := json.Unmarshal(response.Auth.StorageJSON, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Login == nil || saved.Login.AccessToken != "new-access" || saved.Login.RefreshToken != "refresh-token" {
		t.Fatalf("saved login = %+v", saved.Login)
	}
	if !response.NextRefreshAfter.After(time.Now()) {
		t.Fatalf("next refresh = %v", response.NextRefreshAfter)
	}
}

func TestLegacyCredentialRefreshIsUnsupported(t *testing.T) {
	_, err := refreshCredential(pluginapi.AuthRefreshRequest{StorageJSON: syntheticCredential()}, fakeSender{})
	var pluginErr *pluginabi.Error
	if !errors.As(err, &pluginErr) || pluginErr.Code != pluginabi.ErrorCodeNotImplemented {
		t.Fatalf("refresh error = %v", err)
	}
}

func TestRetryAfterBoundsAndStatusMapping(t *testing.T) {
	for _, tc := range []struct {
		status int
		header string
		code   string
		wait   int
	}{
		{http.StatusTooManyRequests, "7", pluginabi.ErrorCodeTransientRateLimit, 7},
		{http.StatusTooManyRequests, "999999", pluginabi.ErrorCodeTransientRateLimit, 3600},
		{http.StatusServiceUnavailable, "11", "upstream_error", 11},
		{http.StatusPaymentRequired, "", "payment_required", 0},
		{http.StatusRequestTimeout, "", "upstream_error", 0},
		{http.StatusBadRequest, "", pluginabi.ErrorCodeRequestScoped, 0},
	} {
		err := classifyFailure(tc.status, http.Header{"Retry-After": []string{tc.header}}, nil)
		var pluginErr *pluginabi.Error
		if !errors.As(err, &pluginErr) || pluginErr.Code != tc.code || pluginErr.RetryAfterSeconds != tc.wait || pluginErr.HTTPStatus != tc.status {
			t.Fatalf("status %d error = %#v", tc.status, err)
		}
	}
}

func TestTransportAndSuccessEnvelopeErrors(t *testing.T) {
	_, err := execute(pluginapi.ExecutorRequest{Model: "step-5", StorageJSON: syntheticCredential(), Payload: []byte(`{"max_tokens":8,"messages":[{"role":"user","content":"ping"}]}`)}, fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{}, errors.New("synthetic transport failure")
	}})
	var pluginErr *pluginabi.Error
	if !errors.As(err, &pluginErr) || pluginErr.Code != pluginabi.ErrorCodeTransientTransport {
		t.Fatalf("transport error = %v", err)
	}

	_, err = execute(pluginapi.ExecutorRequest{Model: "step-5", StorageJSON: syntheticCredential(), Payload: []byte(`{"max_tokens":8,"messages":[{"role":"user","content":"ping"}]}`)}, fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"private detail"}}`)}, nil
	}})
	if !errors.As(err, &pluginErr) || pluginErr.Code != pluginabi.ErrorCodeRequestScoped || strings.Contains(err.Error(), "private detail") {
		t.Fatalf("success envelope error = %v", err)
	}
}

func TestPreciseMaxTokensAndMessageValidation(t *testing.T) {
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"data":[{"id":"step-5","model_type":"大语言模型"}]}`)}, nil
	}}
	payload := []byte(`{"max_tokens":9007199254740993,"messages":[{"role":"user","content":"ping"}]}`)
	plan, err := prepareRequest(pluginapi.ExecutorRequest{Model: "step-5", StorageJSON: syntheticCredential(), Payload: payload}, sender)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(plan.HTTP.Body, []byte("9007199254740993")) {
		t.Fatalf("max_tokens lost precision: %s", plan.HTTP.Body)
	}
	for _, invalid := range []string{
		`{"max_tokens":8,"messages":[null]}`,
		`{"max_tokens":8,"messages":[{}]}`,
		`{"max_tokens":8,"messages":[{"role":"user"}]}`,
	} {
		if _, err := prepareRequest(pluginapi.ExecutorRequest{Model: "step-5", StorageJSON: syntheticCredential(), Payload: []byte(invalid)}, sender); err == nil {
			t.Fatalf("invalid message accepted: %s", invalid)
		}
	}
}

func TestQuotaUnicodeExpiryAndTimeBounds(t *testing.T) {
	label := strings.Repeat("\x00", 600) + "礼物"
	raw, _ := json.Marshal(map[string]any{"schema_version": 1, "quota": map[string]any{"credit_buckets": []any{map[string]any{"type": label, "total": "10", "remaining": "5", "expires_at_ms": 1893456000000, "resets_at_ms": 9223372036854775807}}}})
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: raw}, nil
	}}
	response, err := quotaFetch(pluginapi.QuotaFetchRequest{StorageJSON: syntheticCredential()}, sender)
	if err != nil {
		t.Fatal(err)
	}
	bucket := response.Groups[0].Buckets[0]
	if bucket.Window != "礼物" || !strings.Contains(bucket.Description, "expires 2030-01-01") || bucket.ResetTime != "" {
		t.Fatalf("bucket = %#v", bucket)
	}
}

func TestSuccessResponseWithNullErrorIsAccepted(t *testing.T) {
	cleanupState()
	t.Cleanup(cleanupState)
	calls := 0
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		calls++
		if calls == 1 {
			return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"data":[{"id":"step-5","model_type":"大语言模型"}]}`)}, nil
		}
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"type":"message","error":null,"content":[]}`)}, nil
	}}
	response, err := execute(pluginapi.ExecutorRequest{Model: "step-5", StorageJSON: syntheticCredential(), Payload: []byte(`{"max_tokens":8,"messages":[{"role":"user","content":"ping"}]}`)}, sender)
	if err != nil || !bytes.Contains(response.Payload, []byte(`"type":"message"`)) {
		t.Fatalf("response = %#v, error = %v", response, err)
	}
}

func TestCompleteOversizedSSEEventIsRejected(t *testing.T) {
	framer := streamFramer{dataOnly: true}
	frames := framer.next([]byte("data: " + strings.Repeat("x", maxSSEFrameBytes) + "\n\n"))
	if len(frames) != 0 || framer.failure == nil || framer.failure.HTTPStatus != http.StatusBadGateway {
		t.Fatalf("frames = %d, failure = %#v", len(frames), framer.failure)
	}
}

func TestRefreshHTTPUnauthorizedRequiresSignIn(t *testing.T) {
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{StatusCode: http.StatusUnauthorized, Body: []byte(`{"message":"expired"}`)}, nil
	}}
	_, err := refreshCredential(pluginapi.AuthRefreshRequest{StorageJSON: []byte(`{"type":"stepcode","access":"synthetic-key","profile":"step_plan","login":{"accessToken":"old","refreshToken":"refresh","deviceId":"device","appId":"app","expiresIn":1800}}`)}, sender)
	var pluginErr *pluginabi.Error
	if !errors.As(err, &pluginErr) || pluginErr.Code != "reauth_required" || pluginErr.HTTPStatus != http.StatusUnauthorized {
		t.Fatalf("refresh error = %v", err)
	}
}

func TestMessagesPayloadRejectsTrailingJSON(t *testing.T) {
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"data":[{"id":"step-5","model_type":"大语言模型"}]}`)}, nil
	}}
	payload := []byte(`{"max_tokens":8,"messages":[{"role":"user","content":"ping"}]} {"extra":true}`)
	if _, err := prepareRequest(pluginapi.ExecutorRequest{Model: "step-5", StorageJSON: syntheticCredential(), Payload: payload}, sender); err == nil {
		t.Fatal("trailing JSON value was accepted")
	}
}

func TestCredentialControlCharactersAreRejected(t *testing.T) {
	base := map[string]any{"type": "stepcode", "access": "synthetic-key", "profile": "step_plan"}
	for _, field := range []string{"access", "refresh", "uid"} {
		for _, value := range []string{"bad\x00value", "bad\rvalue", "bad\u2028value"} {
			rawMap := make(map[string]any, len(base))
			for key, item := range base {
				rawMap[key] = item
			}
			rawMap[field] = value
			raw, _ := json.Marshal(rawMap)
			if _, err := readCredential(raw); err == nil {
				t.Fatalf("%s control character was accepted: %q", field, value)
			}
		}
	}
}

func TestConcurrentLoginPollReturnsPending(t *testing.T) {
	cleanupState()
	t.Cleanup(cleanupState)
	expires := time.Now().Add(10 * time.Minute).Unix()
	initSender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		body, _ := json.Marshal(map[string]any{"status": 0, "flow_id": "flow-123", "poll_interval_sec": 1, "expires_at": expires})
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}}
	started, err := startLogin(pluginapi.AuthLoginStartRequest{Provider: sitePlan}, initSender)
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	entered := make(chan struct{})
	var once sync.Once
	pollSender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		once.Do(func() { close(entered) })
		<-release
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"status":0,"state":"pending"}`)}, nil
	}}
	first := make(chan error, 1)
	go func() {
		_, err := pollLogin(pluginapi.AuthLoginPollRequest{State: started.State}, pollSender)
		first <- err
	}()
	<-entered
	second, err := pollLogin(pluginapi.AuthLoginPollRequest{State: started.State}, pollSender)
	if err != nil || second.Status != pluginapi.AuthLoginStatusPending {
		t.Fatalf("concurrent poll = %#v, %v", second, err)
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
}

func TestLoginReadyCanBeRetried(t *testing.T) {
	cleanupState()
	t.Cleanup(cleanupState)
	expires := time.Now().Add(10 * time.Minute).Unix()
	sender := fakeSender{do: func(req pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		if req.Method == http.MethodPost {
			body, _ := json.Marshal(map[string]any{"status": 0, "flow_id": "flow-123", "poll_interval_sec": 1, "expires_at": expires})
			return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
		}
		body := []byte(`{"status":0,"state":"ready","credential":{"api_key":"synthetic-key"}}`)
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}}
	started, err := startLogin(pluginapi.AuthLoginStartRequest{Provider: sitePlan}, sender)
	if err != nil {
		t.Fatal(err)
	}
	first, err := pollLogin(pluginapi.AuthLoginPollRequest{State: started.State}, sender)
	if err != nil || first.Status != pluginapi.AuthLoginStatusSuccess {
		t.Fatalf("first poll = %#v, %v", first, err)
	}
	second, err := pollLogin(pluginapi.AuthLoginPollRequest{State: started.State}, fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		t.Fatal("ready result unexpectedly called upstream")
		return pluginapi.HTTPResponse{}, nil
	}})
	if err != nil || second.Status != pluginapi.AuthLoginStatusSuccess || second.Auth.ID != first.Auth.ID {
		t.Fatalf("retry poll = %#v, %v", second, err)
	}
}

func TestLoginExpiryDuringPollIsRejected(t *testing.T) {
	cleanupState()
	t.Cleanup(cleanupState)
	expires := time.Now().Add(10 * time.Minute).Unix()
	sender := fakeSender{do: func(req pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		if req.Method == http.MethodPost {
			body, _ := json.Marshal(map[string]any{"status": 0, "flow_id": "flow-123", "poll_interval_sec": 1, "expires_at": expires})
			return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
		}
		time.Sleep(150 * time.Millisecond)
		body := []byte(`{"status":0,"state":"ready","credential":{"api_key":"synthetic-key"}}`)
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}}
	started, err := startLogin(pluginapi.AuthLoginStartRequest{Provider: sitePlan}, sender)
	if err != nil {
		t.Fatal(err)
	}
	loginFlows.Lock()
	flow := loginFlows.items[started.State]
	flow.ExpiresAt = time.Now().Add(100 * time.Millisecond)
	loginFlows.items[started.State] = flow
	loginFlows.Unlock()
	if _, err := pollLogin(pluginapi.AuthLoginPollRequest{State: started.State}, sender); err == nil {
		t.Fatal("expired login result was accepted")
	}
}

func TestRefreshAnonymousModeRequiresSignIn(t *testing.T) {
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		body := []byte(`{"accessToken":{"raw":"anonymous","mode":1,"duration":1800}}`)
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}}
	_, err := refreshCredential(pluginapi.AuthRefreshRequest{StorageJSON: []byte(`{"type":"stepcode","access":"synthetic-key","profile":"step_plan","login":{"accessToken":"old","refreshToken":"refresh","deviceId":"device","appId":"app","expiresIn":1800}}`)}, sender)
	var pluginErr *pluginabi.Error
	if !errors.As(err, &pluginErr) || pluginErr.Code != "reauth_required" || pluginErr.HTTPStatus != http.StatusUnauthorized {
		t.Fatalf("refresh error = %v", err)
	}
}
