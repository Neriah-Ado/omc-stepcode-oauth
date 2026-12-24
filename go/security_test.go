package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestParseStepModelsRejectsInvalidModelID(t *testing.T) {
	raw := []byte(`{"data":[{"id":"bad\nid","model_type":"大语言模型"}]}`)
	if _, err := parseStepModels(raw); err == nil {
		t.Fatal("invalid model id was accepted")
	}
}

func TestParseStepModelsRejectsExcessiveModelCount(t *testing.T) {
	items := make([]map[string]any, 0, 513)
	for i := 0; i < 513; i++ {
		items = append(items, map[string]any{"id": fmt.Sprintf("model-%d", i), "model_type": "大语言模型"})
	}
	raw, err := json.Marshal(map[string]any{"data": items})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseStepModels(raw); err == nil {
		t.Fatal("excessive model list was accepted")
	}
}

func TestParseStepModelsRejectsInvalidReasoningEffort(t *testing.T) {
	raw := []byte(`{"data":[{"id":"step-5","model_type":"大语言模型","reasoning_effort_support_list":["low","bad\nvalue"]}]}`)
	if _, err := parseStepModels(raw); err == nil {
		t.Fatal("invalid reasoning effort was accepted")
	}
}

func TestConfigureRejectsExcessiveExcludeModels(t *testing.T) {
	values := make([]string, 0, 257)
	for i := 0; i < 257; i++ {
		values = append(values, fmt.Sprintf("model-%d", i))
	}
	raw, err := json.Marshal(map[string]any{"exclude_models": values})
	if err != nil {
		t.Fatal(err)
	}
	if err := configure(raw); err == nil {
		t.Fatal("excessive exclude_models list was accepted")
	}
	_ = configure(nil)
}

func TestParseCreditRejectsOversizedValue(t *testing.T) {
	if got := parseCredit(strings.Repeat("9", 10000)); got.Sign() != 0 {
		t.Fatal("oversized credit value was parsed")
	}
}

func TestStartLoginCapsPendingFlows(t *testing.T) {
	cleanupState()
	t.Cleanup(cleanupState)
	expires := time.Now().Add(10 * time.Minute).Unix()
	calls := 0
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		calls++
		body, _ := json.Marshal(map[string]any{"status": 0, "flow_id": "flow-123", "poll_interval_sec": 1, "expires_at": expires})
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}}
	for i := 0; i < 256; i++ {
		if _, err := startLogin(pluginapi.AuthLoginStartRequest{Provider: sitePlan}, sender); err != nil {
			t.Fatalf("login flow %d: %v", i, err)
		}
	}
	if _, err := startLogin(pluginapi.AuthLoginStartRequest{Provider: sitePlan}, sender); err == nil {
		t.Fatal("pending login flow limit was not enforced")
	}
	if calls != maxPendingLoginFlows {
		t.Fatalf("upstream init calls = %d, want %d", calls, maxPendingLoginFlows)
	}
}

func TestStartLoginRejectsExcessiveDeadline(t *testing.T) {
	cleanupState()
	t.Cleanup(cleanupState)
	expires := time.Now().Add(24 * time.Hour).Unix()
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		body, _ := json.Marshal(map[string]any{"status": 0, "flow_id": "flow-123", "poll_interval_sec": 1, "expires_at": expires})
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}}
	if _, err := startLogin(pluginapi.AuthLoginStartRequest{Provider: sitePlan}, sender); err == nil {
		t.Fatal("excessive login deadline was accepted")
	}
}

func TestLimiterReconfigureDoesNotBypassLimit(t *testing.T) {
	if err := configure([]byte("max_concurrency: 2\n")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = configure(nil); cleanupState() })
	first, err := acquireCredential("auth-reconfigure", syntheticCredential())
	if err != nil {
		t.Fatal(err)
	}
	second, err := acquireCredential("auth-reconfigure", syntheticCredential())
	if err != nil {
		first()
		t.Fatal(err)
	}
	if err := configure([]byte("max_concurrency: 1\n")); err != nil {
		first()
		second()
		t.Fatal(err)
	}
	acquired := make(chan struct{})
	go func() {
		third, err := acquireCredential("auth-reconfigure", syntheticCredential())
		if err == nil {
			third()
		}
		close(acquired)
	}()
	select {
	case <-acquired:
		t.Fatal("lowered limit admitted a request while the credential was still active")
	case <-time.After(50 * time.Millisecond):
	}
	first()
	select {
	case <-acquired:
		t.Fatal("lowered limit admitted a request before the credential drained")
	case <-time.After(50 * time.Millisecond):
	}
	second()
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("credential request remained blocked after the credential drained")
	}
}

func TestParseAuthPreservesManagementMetadata(t *testing.T) {
	raw := []byte(`{"type":"stepcode","access":"synthetic-key","profile":"step_plan","note":"keep-me","prefix":"sc","priority":7,"request_retry":2}`)
	response := parseAuth(pluginapi.AuthParseRequest{RawJSON: raw, FileName: "stepcode.json"})
	if !response.Handled {
		t.Fatal("auth was not handled")
	}
	for key, want := range map[string]any{"note": "keep-me", "prefix": "sc", "priority": float64(7), "request_retry": float64(2)} {
		if got := response.Auth.Metadata[key]; got != want {
			t.Fatalf("metadata[%q] = %#v, want %#v", key, got, want)
		}
	}
}

func TestRefreshPreservesManagementMetadata(t *testing.T) {
	sender := fakeSender{do: func(req pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		body := []byte(`{"accessToken":{"raw":"new-access","mode":2,"duration":1800}}`)
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}}
	response, err := refreshCredential(pluginapi.AuthRefreshRequest{
		StorageJSON: []byte(`{"type":"stepcode","access":"synthetic-key","profile":"step_plan","priority":9,"login":{"accessToken":"old-access","refreshToken":"refresh","deviceId":"device","appId":"app","expiresIn":1800}}`),
		Metadata:    map[string]any{"note": "runtime-note", "prefix": "sc"},
	}, sender)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{"note": "runtime-note", "prefix": "sc", "priority": float64(9)} {
		if got := response.Auth.Metadata[key]; got != want {
			t.Fatalf("metadata[%q] = %#v, want %#v", key, got, want)
		}
	}
}

func TestFindModelUsesLiveListBeforeFallback(t *testing.T) {
	cleanupState()
	t.Cleanup(cleanupState)
	called := false
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		called = true
		body := []byte(`{"data":[{"id":"step-live","model_type":"大语言模型"}]}`)
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}}
	var c credential
	if err := json.Unmarshal(syntheticCredential(), &c); err != nil {
		t.Fatal(err)
	}
	if _, ok := findModel(sender, c, "step-5"); ok {
		t.Fatal("stale fallback model was routed without consulting the live list")
	}
	if !called {
		t.Fatal("live model list was not consulted")
	}
}

func TestClassifyFailureDoesNotExposeServerDetails(t *testing.T) {
	err := classifyFailure(http.StatusInternalServerError, nil, []byte(`{"message":"private upstream detail"}`))
	if err == nil || strings.Contains(err.Error(), "private upstream detail") {
		t.Fatalf("server details were exposed: %v", err)
	}
}

func TestStreamFramerBoundsPendingEvent(t *testing.T) {
	framer := streamFramer{dataOnly: true}
	framer.next(bytes.Repeat([]byte("x"), 2<<20))
	if len(framer.pending) > 1<<20 {
		t.Fatalf("pending SSE event grew to %d bytes", len(framer.pending))
	}
}

func TestPumpStreamReportsHostChunkError(t *testing.T) {
	released := make(chan struct{})
	closed := make(chan *pluginabi.Error, 1)
	pump := streamPump{
		read: func(string) (hostReadResponse, error) {
			return hostReadResponse{Error: "synthetic failure", Done: true}, nil
		},
		emit: func(string, []byte) error {
			t.Fatal("failed stream emitted a payload")
			return nil
		},
		closeSource: func(string) {},
		closeTarget: func(_ string, failure *pluginabi.Error) {
			closed <- failure
		},
	}
	pumpStreamWith(pump, "source", "target", true, func() { close(released) })
	select {
	case failure := <-closed:
		if failure == nil || failure.Code != pluginabi.ErrorCodeStreamTruncated {
			t.Fatalf("stream failure = %#v", failure)
		}
	case <-time.After(time.Second):
		t.Fatal("target stream was not closed")
	}
	select {
	case <-released:
	case <-time.After(time.Second):
		t.Fatal("credential slot was not released")
	}
}

func TestStreamFramerClassifiesErrorEvent(t *testing.T) {
	framer := streamFramer{dataOnly: true}
	frames := framer.next([]byte("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\"}}\n\n"))
	if len(frames) != 0 || framer.failure == nil || framer.failure.HTTPStatus != http.StatusTooManyRequests {
		t.Fatalf("frames = %q, failure = %#v", frames, framer.failure)
	}
}

func TestStreamFramerHandlesSplitCRLF(t *testing.T) {
	framer := streamFramer{dataOnly: true}
	var frames [][]byte
	frames = append(frames, framer.next([]byte("event: message_start\r"))...)
	frames = append(frames, framer.next([]byte("\ndata: {\"type\":\"message_start\"}\r"))...)
	frames = append(frames, framer.next([]byte("\n\r"))...)
	frames = append(frames, framer.next([]byte("\n"))...)
	if len(frames) != 1 || string(frames[0]) != "data: {\"type\":\"message_start\"}\n\n" {
		t.Fatalf("frames = %q", frames)
	}
}

func TestQuotaFetchRejectsExponentCredits(t *testing.T) {
	if got := parseCredit("1e1000000"); got.Sign() != 0 {
		t.Fatal("exponent credit was parsed")
	}
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		body := []byte(`{"schema_version":1,"quota":{"credit_buckets":[{"type":"gift","total":"1e1000000","remaining":"1"}]}}`)
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}}
	if _, err := quotaFetch(pluginapi.QuotaFetchRequest{StorageJSON: syntheticCredential()}, sender); err == nil {
		t.Fatal("invalid exponent credit was accepted")
	}
}

func TestQuotaFetchRejectsExcessiveBuckets(t *testing.T) {
	buckets := make([]map[string]any, 0, maxCreditBuckets+1)
	for i := 0; i <= maxCreditBuckets; i++ {
		buckets = append(buckets, map[string]any{"type": "gift", "total": "1", "remaining": "1"})
	}
	raw, err := json.Marshal(map[string]any{"schema_version": 1, "quota": map[string]any{"credit_buckets": buckets}})
	if err != nil {
		t.Fatal(err)
	}
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: raw}, nil
	}}
	if _, err := quotaFetch(pluginapi.QuotaFetchRequest{StorageJSON: syntheticCredential()}, sender); err == nil {
		t.Fatal("excessive quota buckets were accepted")
	}
}

func TestModelCacheBounded(t *testing.T) {
	cleanupState()
	t.Cleanup(cleanupState)
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		body := []byte(`{"data":[{"id":"step-live","model_type":"大语言模型"}]}`)
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}}
	credentials := make([]credential, 0, maxModelCacheEntries+32)
	for i := 0; i < maxModelCacheEntries+32; i++ {
		c := credential{Type: credentialProvider, Access: fmt.Sprintf("synthetic-%d", i), Profile: sitePlan}
		credentials = append(credentials, c)
		if _, err := fetchModels(sender, c, true); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	modelCache.Lock()
	size := len(modelCache.items)
	_, oldestPresent := modelCache.items[modelKey(credentials[0])]
	_, newestPresent := modelCache.items[modelKey(credentials[len(credentials)-1])]
	modelCache.Unlock()
	if size != maxModelCacheEntries || oldestPresent || !newestPresent {
		t.Fatalf("cache size=%d oldest=%t newest=%t", size, oldestPresent, newestPresent)
	}
}

func TestParseAuthRejectsForeignProviderAndBlankWrapper(t *testing.T) {
	valid := []byte(`{"type":"stepcode","access":"synthetic-key","profile":"step_plan"}`)
	if response := parseAuth(pluginapi.AuthParseRequest{Provider: "other", RawJSON: valid}); response.Handled {
		t.Fatal("foreign provider was handled")
	}
	blank := []byte(`{"step":{"access":" \t\n","profile":"step_plan"}}`)
	if response := parseAuth(pluginapi.AuthParseRequest{Provider: pluginID, RawJSON: blank}); response.Handled {
		t.Fatal("blank wrapped credential was handled")
	}
}

func TestManagementResourcesUseDefensiveHeaders(t *testing.T) {
	for _, path := range []string{resourcePrefix + pluginLogo, resourcePrefix + "omc.json"} {
		response, err := handleManagementResource(pluginapi.ManagementRequest{Method: http.MethodGet, Path: path})
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusOK || response.Headers.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("resource response = %#v", response)
		}
		if got := response.Headers.Get("Content-Security-Policy"); got != "default-src 'none'; frame-ancestors 'none'; sandbox" {
			t.Fatalf("CSP = %q", got)
		}
		if got := response.Headers.Get("Cache-Control"); got != "public, max-age=300" {
			t.Fatalf("Cache-Control = %q", got)
		}
	}
	for _, request := range []pluginapi.ManagementRequest{
		{Method: http.MethodPost, Path: resourcePrefix + pluginLogo},
		{Method: http.MethodGet, Path: resourcePrefix + "../omc.json"},
		{Method: http.MethodGet, Path: resourcePrefix + "omc.json?x=1"},
	} {
		response, err := handleManagementResource(request)
		if err != nil || response.StatusCode == http.StatusOK {
			t.Fatalf("unexpected resource response: %#v, %v", response, err)
		}
	}
}

func TestClassifyFailureUsesRetryAfter(t *testing.T) {
	err := classifyFailure(http.StatusTooManyRequests, http.Header{"Retry-After": []string{"7"}}, nil)
	var pluginErr *pluginabi.Error
	if !errors.As(err, &pluginErr) || pluginErr.RetryAfterSeconds != 7 || pluginErr.Code != pluginabi.ErrorCodeTransientRateLimit {
		t.Fatalf("rate limit error = %#v", err)
	}
}

func TestPrepareRequestRejectsInvalidMaxTokens(t *testing.T) {
	for _, payload := range []string{
		`{"max_tokens":0,"messages":[{"role":"user","content":"ping"}]}`,
		`{"max_tokens":1.5,"messages":[{"role":"user","content":"ping"}]}`,
		`{"max_tokens":64,"messages":[]}`,
	} {
		_, err := prepareRequest(pluginapi.ExecutorRequest{Model: "step-5", StorageJSON: syntheticCredential(), Payload: []byte(payload)}, fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
			return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"data":[{"id":"step-5","model_type":"大语言模型"}]}`)}, nil
		}})
		if err == nil {
			t.Fatalf("invalid payload was accepted: %s", payload)
		}
	}
}

func TestModelDiscoverySingleflight(t *testing.T) {
	cleanupState()
	t.Cleanup(cleanupState)
	var calls atomic.Int32
	release := make(chan struct{})
	started := make(chan struct{})
	sender := fakeSender{do: func(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		calls.Add(1)
		close(started)
		<-release
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"data":[{"id":"step-live","model_type":"大语言模型"}]}`)}, nil
	}}
	var wg sync.WaitGroup
	begin := make(chan struct{})
	results := make(chan error, 32)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-begin
			c := credential{Type: credentialProvider, Access: "singleflight-key", Profile: sitePlan}
			models, err := fetchModels(sender, c, true)
			if err == nil && (len(models) != 1 || models[0].ID != "step-live") {
				err = fmt.Errorf("unexpected models: %+v", models)
			}
			results <- err
		}()
	}
	close(begin)
	<-started
	key := modelKey(credential{Type: credentialProvider, Access: "singleflight-key", Profile: sitePlan})
	deadline := time.Now().Add(time.Second)
	for {
		modelCache.Lock()
		waiting := modelCache.waiters[key] == 31
		modelCache.Unlock()
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("singleflight waiters did not join")
		}
		runtime.Gosched()
	}
	close(release)
	wg.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("upstream model calls = %d, want 1", got)
	}
}

func TestPumpStreamRejectsEmptyStream(t *testing.T) {
	closed := make(chan *pluginabi.Error, 1)
	pump := streamPump{
		read: func(string) (hostReadResponse, error) {
			return hostReadResponse{Done: true}, nil
		},
		emit:        func(string, []byte) error { return nil },
		closeSource: func(string) {},
		closeTarget: func(_ string, failure *pluginabi.Error) {
			closed <- failure
		},
	}
	pumpStreamWith(pump, "source", "target", true, func() {})
	if failure := <-closed; failure == nil || failure.HTTPStatus != http.StatusBadGateway {
		t.Fatalf("empty stream failure = %#v", failure)
	}
}

func FuzzStreamFramer(f *testing.F) {
	f.Add([]byte("event: message_start\ndata: {\"type\":\"message_start\"}\n\n"))
	f.Add([]byte("event: error\ndata: {\"type\":\"error\"}\n\n"))
	f.Add([]byte("data: partial"))
	f.Add([]byte("event: message_start\rdata: {\"type\":\"message_start\"}\r\r"))
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, dataOnly := range []bool{false, true} {
			wholeOut, wholeFailure := runFuzzFramer(dataOnly, [][]byte{data})
			byteOut, byteFailure := runFuzzFramer(dataOnly, splitBytes(data))
			splitOut, splitFailure := runFuzzFramer(dataOnly, splitFuzzChunks(data))
			if !sameFuzzFailure(wholeFailure, byteFailure) || !sameFuzzFailure(wholeFailure, splitFailure) {
				t.Fatalf("chunk-dependent failure: whole=%v byte=%v split=%v", wholeFailure, byteFailure, splitFailure)
			}
			if !sameFuzzFrames(wholeOut, byteOut) || !sameFuzzFrames(wholeOut, splitOut) {
				t.Fatalf("chunk-dependent output: whole=%q byte=%q split=%q", wholeOut, byteOut, splitOut)
			}
			if !dataOnly && wholeFailure == nil && !bytes.Equal(bytes.Join(wholeOut, nil), data) {
				t.Fatalf("raw bytes changed: got=%q want=%q", bytes.Join(wholeOut, nil), data)
			}
			if dataOnly && wholeFailure == nil {
				for _, frame := range wholeOut {
					if !bytes.HasPrefix(frame, []byte("data: ")) {
						t.Fatalf("invalid framed payload: %q", frame)
					}
				}
			}
			if containsSSEErrorEvent(data) && wholeFailure == nil {
				t.Fatal("error event was not classified")
			}
		}
	})
}

func containsSSEErrorEvent(data []byte) bool {
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	data = bytes.ReplaceAll(data, []byte("\r"), []byte("\n"))
	for _, event := range bytes.Split(data, []byte("\n\n")) {
		eventName := ""
		payload := false
		for _, line := range bytes.Split(event, []byte("\n")) {
			if bytes.HasPrefix(line, []byte("event:")) {
				eventName = strings.TrimSpace(string(line[len("event:"):]))
			}
			if bytes.HasPrefix(line, []byte("data:")) && len(bytes.TrimSpace(line[len("data:"):])) > 0 {
				payload = true
			}
		}
		if eventName == "error" && payload {
			return true
		}
	}
	return false
}

func runFuzzFramer(dataOnly bool, chunks [][]byte) ([][]byte, *pluginabi.Error) {
	framer := streamFramer{dataOnly: dataOnly}
	var out [][]byte
	for _, chunk := range chunks {
		out = append(out, framer.next(chunk)...)
		if framer.failure != nil {
			return out, framer.failure
		}
	}
	out = append(out, framer.flush()...)
	return out, framer.failure
}

func splitBytes(data []byte) [][]byte {
	chunks := make([][]byte, 0, len(data))
	for i := range data {
		chunks = append(chunks, data[i:i+1])
	}
	return chunks
}

func splitFuzzChunks(data []byte) [][]byte {
	var chunks [][]byte
	for len(data) > 0 {
		step := int(data[0])%23 + 1
		if step > len(data) {
			step = len(data)
		}
		chunks = append(chunks, data[:step])
		data = data[step:]
	}
	return chunks
}

func FuzzParseStepModels(f *testing.F) {
	f.Add([]byte(`{"data":[{"id":"step-5","model_type":"大语言模型"}]}`))
	f.Add([]byte(`{"data":[]}`))
	f.Add([]byte(`{"data":[{"id":"bad\nid"}]}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		models, err := parseStepModels(raw)
		if err != nil {
			return
		}
		if len(models) > maxModelCount {
			t.Fatalf("too many models: %d", len(models))
		}
		for i, model := range models {
			if !fuzzModelIDPattern.MatchString(model.ID) || model.ID != strings.ToLower(model.ID) {
				t.Fatalf("invalid model id: %q", model.ID)
			}
			if len(model.Efforts) > maxReasoningEfforts {
				t.Fatalf("too many efforts: %d", len(model.Efforts))
			}
			seenEfforts := map[string]struct{}{}
			for _, effort := range model.Efforts {
				if !fuzzEffortPattern.MatchString(effort) || effort != strings.ToLower(effort) {
					t.Fatalf("invalid effort: %q", effort)
				}
				if _, exists := seenEfforts[effort]; exists {
					t.Fatalf("duplicate effort: %q", effort)
				}
				seenEfforts[effort] = struct{}{}
			}
			if i > 0 && models[i-1].ID >= model.ID {
				t.Fatalf("models are not strictly sorted: %+v", models)
			}
		}
	})
}

func sameFuzzFailure(a, b *pluginabi.Error) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Code == b.Code && a.HTTPStatus == b.HTTPStatus && a.Message == b.Message
}

func sameFuzzFrames(a, b [][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !bytes.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}

var (
	fuzzModelIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]{0,127}$`)
	fuzzEffortPattern  = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
)
