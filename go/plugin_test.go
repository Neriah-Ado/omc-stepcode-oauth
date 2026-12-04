package main

import (
	"encoding/json"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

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

func TestNormalizeChatUsesSystemAndMaxTokens(t *testing.T) {
	chat := map[string]any{
		"max_completion_tokens": 64,
		"messages": []any{
			map[string]any{"role": "developer", "content": "be concise"},
			map[string]any{"role": "user", "content": "ping"},
		},
	}
	normalizeChat(chat)
	if chat["max_tokens"] != 64 {
		t.Fatalf("max_tokens = %#v", chat["max_tokens"])
	}
	if _, exists := chat["max_completion_tokens"]; exists {
		t.Fatal("max_completion_tokens was not removed")
	}
	messages := chat["messages"].([]any)
	if messages[0].(map[string]any)["role"] != "system" {
		t.Fatalf("first role = %#v", messages[0])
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
}
