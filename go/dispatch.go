package main

import (
	"encoding/json"
	"net/http"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

var pluginVersion = "0.1.0"

type rpcAuthStart struct {
	pluginapi.AuthLoginStartRequest
	CallbackID string `json:"host_callback_id"`
}

type rpcAuthPoll struct {
	pluginapi.AuthLoginPollRequest
	CallbackID string `json:"host_callback_id"`
}

type rpcAuthRefresh struct {
	pluginapi.AuthRefreshRequest
	CallbackID string `json:"host_callback_id"`
}

type rpcModel struct {
	pluginapi.AuthModelRequest
	CallbackID string `json:"host_callback_id"`
}

type rpcQuota struct {
	pluginapi.QuotaFetchRequest
	CallbackID string `json:"host_callback_id"`
}

type rpcManagement struct {
	pluginapi.ManagementRequest
	CallbackID string `json:"host_callback_id"`
}

type rpcExecution struct {
	pluginapi.ExecutorRequest
	CallbackID string `json:"host_callback_id"`
	StreamID   string `json:"stream_id"`
}

func unmarshal(raw []byte, out any) error {
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if json.Unmarshal(raw, out) != nil {
		return pluginabi.NewError("invalid_request", "invalid plugin request", http.StatusBadRequest)
	}
	return nil
}

func registration() any {
	return map[string]any{
		"schema_version": pluginabi.SchemaVersion,
		"metadata": pluginapi.Metadata{
			Name:             "OMC StepCode OAuth",
			Version:          pluginVersion,
			Author:           "Neriah-Ado",
			GitHubRepository: "https://github.com/Neriah-Ado/omc-stepcode-oauth",
			Logo:             resourceAssetURL(pluginLogo),
			ConfigFields: []pluginapi.ConfigField{
				{Name: "site", Type: pluginapi.ConfigFieldTypeEnum, Default: sitePlan, EnumValues: []string{sitePlan, sitePlanOversea}, Description: "Fallback login profile when a login request names no entry."},
				{Name: "max_concurrency", Type: pluginapi.ConfigFieldTypeInteger, Default: 3, Description: "Maximum simultaneous requests per credential."},
				{Name: "app_version", Type: pluginapi.ConfigFieldTypeString, Default: defaultAppVersion, Description: "StepCode client version sent in User-Agent and x-step-client-version."},
				{Name: "cli_version", Type: pluginapi.ConfigFieldTypeString, Default: defaultCLIVersion, Description: "StepCode CLI version reported to the provider."},
				{Name: "stepcode_auth_path", Type: pluginapi.ConfigFieldTypeString, Default: defaultConfig().StepCodeAuthPath, Description: "Optional path to the StepCode auth.json used for manual import."},
				{Name: "exclude_models", Type: pluginapi.ConfigFieldTypeArray, Default: []string{}, Description: "Model ids this plugin never advertises."},
			},
		},
		"capabilities": map[string]any{
			"auth_provider":           true,
			"model_provider":          true,
			"executor":                true,
			"executor_model_scope":    "oauth",
			"executor_input_formats":  []string{"openai"},
			"executor_output_formats": []string{"openai"},
			"quota_provider":          true,
			"management_api":          true,
		},
	}
}

func handleMethod(method string, raw []byte) (any, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		var request struct {
			ConfigYAML []byte `json:"config_yaml"`
		}
		if err := unmarshal(raw, &request); err != nil {
			return nil, err
		}
		if err := configure(request.ConfigYAML); err != nil {
			return nil, pluginabi.NewError("invalid_config", err.Error(), http.StatusBadRequest)
		}
		return registration(), nil
	case pluginabi.MethodPluginQuiesce, pluginabi.MethodPluginShutdown:
		loginFlows.Lock()
		loginFlows.items = map[string]pendingLogin{}
		loginFlows.Unlock()
		return map[string]any{}, nil
	case pluginabi.MethodAuthIdentifier:
		return map[string]any{
			"identifier":           credentialProvider,
			"identifiers":          []string{sitePlan, sitePlanOversea},
			"credential_providers": []string{credentialProvider},
			"entries": []pluginapi.AuthProviderEntry{
				{Identifier: sitePlan, Name: "Step Plan", Logo: resourceAssetURL(pluginLogo)},
				{Identifier: sitePlanOversea, Name: "Step Plan Oversea", Logo: resourceAssetURL(pluginLogo)},
			},
		}, nil
	case pluginabi.MethodExecutorIdentifier, pluginabi.MethodQuotaIdentifier:
		return map[string]string{"identifier": credentialProvider}, nil
	case pluginabi.MethodAuthParse:
		var request pluginapi.AuthParseRequest
		if err := unmarshal(raw, &request); err != nil {
			return nil, err
		}
		return parseAuth(request), nil
	case pluginabi.MethodAuthLoginStart:
		var request rpcAuthStart
		if err := unmarshal(raw, &request); err != nil {
			return nil, err
		}
		value, err := startLogin(request.AuthLoginStartRequest, cpaSender{callbackID: request.CallbackID})
		if err != nil {
			return nil, pluginabi.NewError("auth_error", err.Error(), http.StatusBadGateway)
		}
		return value, nil
	case pluginabi.MethodAuthLoginPoll:
		var request rpcAuthPoll
		if err := unmarshal(raw, &request); err != nil {
			return nil, err
		}
		value, err := pollLogin(request.AuthLoginPollRequest, cpaSender{callbackID: request.CallbackID})
		if err != nil {
			return nil, pluginabi.NewError("auth_error", err.Error(), http.StatusBadRequest)
		}
		return value, nil
	case pluginabi.MethodAuthRefresh:
		var request rpcAuthRefresh
		if err := unmarshal(raw, &request); err != nil {
			return nil, err
		}
		return refreshCredential(request.AuthRefreshRequest)
	case pluginabi.MethodManagementRegister:
		return map[string]any{"resources": []map[string]any{
			{"path": "/" + pluginLogo, "menu": "", "description": "OMC StepCode OAuth plugin mark."},
			{"path": "/omc.json", "menu": "", "description": "Public OMC plugin declaration."},
		}}, nil
	case pluginabi.MethodManagementHandle:
		var request rpcManagement
		if err := unmarshal(raw, &request); err != nil {
			return nil, err
		}
		return handleManagementResource(request.ManagementRequest)
	case pluginabi.MethodModelStatic:
		return staticModels(), nil
	case pluginabi.MethodModelForAuth:
		var request rpcModel
		if err := unmarshal(raw, &request); err != nil {
			return nil, err
		}
		value, err := modelsForAuth(request.AuthModelRequest, cpaSender{callbackID: request.CallbackID})
		if err != nil {
			return nil, pluginabi.NewError("model_error", err.Error(), http.StatusBadGateway)
		}
		return value, nil
	case pluginabi.MethodQuotaDescribe:
		return quotaDescription(), nil
	case pluginabi.MethodQuotaFetch:
		var request rpcQuota
		if err := unmarshal(raw, &request); err != nil {
			return nil, err
		}
		return quotaFetch(request.QuotaFetchRequest, cpaSender{callbackID: request.CallbackID})
	case pluginabi.MethodQuotaReset:
		return quotaReset(), nil
	case pluginabi.MethodExecutorExecute:
		var request rpcExecution
		if err := unmarshal(raw, &request); err != nil {
			return nil, err
		}
		return execute(request.ExecutorRequest, cpaSender{callbackID: request.CallbackID})
	case pluginabi.MethodExecutorExecuteStream:
		var request rpcExecution
		if err := unmarshal(raw, &request); err != nil {
			return nil, err
		}
		return executeStream(request.ExecutorRequest, request.CallbackID, request.StreamID, cpaSender{callbackID: request.CallbackID})
	case pluginabi.MethodExecutorCountTokens:
		return countTokens(), nil
	case pluginabi.MethodExecutorHTTPRequest:
		return nil, pluginabi.NewError("not_supported", "unsupported executor HTTP request", http.StatusNotImplemented)
	default:
		return nil, pluginabi.NewError("unknown_method", "unknown plugin method", http.StatusNotImplemented)
	}
}
