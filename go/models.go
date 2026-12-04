package main

import (
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type stepModel struct {
	ID      string
	Name    string
	Context int64
	Output  int64
	Images  bool
	Reason  bool
	Efforts []string
}

var fallbackCatalogue = []stepModel{
	{ID: "step-3.7-flash", Name: "Step 3.7 Flash", Context: 262144, Images: true, Reason: true, Efforts: []string{"low", "medium", "high"}},
	{ID: "step-router-v1", Name: "Step Router v1", Context: 262144, Reason: true},
	{ID: "step-3.5-flash-2603", Name: "Step 3.5 Flash 2603", Context: 262144, Reason: true, Efforts: []string{"low", "medium", "high"}},
	{ID: "step-3.5-flash", Name: "Step 3.5 Flash", Context: 262144, Reason: true, Efforts: []string{"low", "medium", "high"}},
	{ID: "step-5", Name: "Step 5", Context: 1024000, Output: 64000, Images: true, Reason: true, Efforts: []string{"low", "medium", "high", "xhigh", "max"}},
	{ID: "step-5-preview", Name: "Step 5 Preview", Context: 1024000, Output: 64000, Images: true, Reason: true, Efforts: []string{"low", "medium", "high"}},
}

var modelCache struct {
	sync.Mutex
	items map[string]modelCacheEntry
}

type modelCacheEntry struct {
	At     time.Time
	Models []stepModel
}

func modelKey(c credential) string { return c.Profile + "\x00" + shortID(c.Access) }

func fetchModels(sender httpSender, c credential, force bool) ([]stepModel, error) {
	key := modelKey(c)
	if !force {
		modelCache.Lock()
		entry, ok := modelCache.items[key]
		modelCache.Unlock()
		if ok && time.Since(entry.At) < 10*time.Minute {
			return offerableModels(c, entry.Models), nil
		}
	}
	spec, _ := siteFor(c.Profile)
	headers := http.Header{"Authorization": {"Bearer " + c.Access}}
	raw, err := callJSON(sender, "GET", spec.openAIBase()+"/models", headers, nil)
	if err != nil {
		return nil, err
	}
	models, err := parseStepModels(raw)
	if err != nil {
		return nil, err
	}
	modelCache.Lock()
	if modelCache.items == nil {
		modelCache.items = map[string]modelCacheEntry{}
	}
	modelCache.items[key] = modelCacheEntry{At: time.Now(), Models: models}
	modelCache.Unlock()
	return offerableModels(c, models), nil
}

func parseStepModels(raw []byte) ([]stepModel, error) {
	var answer struct {
		Data []struct {
			ID                     string   `json:"id"`
			ModelType              string   `json:"model_type"`
			MaxInputTokens         int64    `json:"max_input_tokens"`
			MaxOutputTokens        int64    `json:"max_output_tokens"`
			EnableReason           bool     `json:"enable_reason"`
			EnableVisionInput      bool     `json:"enable_vision_input"`
			ReasoningEffortSupport []string `json:"reasoning_effort_support_list"`
		} `json:"data"`
	}
	if decodeObject(raw, &answer) != nil {
		return nil, errors.New("StepCode returned an invalid model list")
	}
	seen := map[string]bool{}
	out := make([]stepModel, 0, len(answer.Data))
	for _, item := range answer.Data {
		id := strings.ToLower(strings.TrimSpace(item.ID))
		if id == "" || seen[id] || modelExcluded(id) {
			continue
		}
		if id != "step-explore" && item.ModelType != "" && item.ModelType != "大语言模型" && item.ModelType != "路由模型" {
			continue
		}
		seen[id] = true
		context := item.MaxInputTokens
		if context <= 0 {
			context = 262144
		}
		out = append(out, stepModel{ID: id, Name: id, Context: context, Output: item.MaxOutputTokens, Images: item.EnableVisionInput, Reason: item.EnableReason || len(item.ReasoningEffortSupport) > 0, Efforts: item.ReasoningEffortSupport})
	}
	if len(out) == 0 {
		return nil, errors.New("StepCode returned no usable chat models")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func offerableModels(c credential, models []stepModel) []stepModel {
	out := make([]stepModel, 0, len(models))
	for _, model := range models {
		if !modelExcluded(model.ID) {
			out = append(out, model)
		}
	}
	return out
}

func staticModels() pluginapi.ModelResponse {
	models := offerableModels(credential{}, fallbackCatalogue)
	return modelResponse(models)
}

func modelsForAuth(req pluginapi.AuthModelRequest, sender httpSender) (pluginapi.ModelResponse, error) {
	c, err := readCredential(req.StorageJSON)
	if err != nil {
		return pluginapi.ModelResponse{}, err
	}
	models, err := fetchModels(sender, c, false)
	if err != nil {
		models = offerableModels(c, fallbackCatalogue)
	}
	return modelResponse(models), nil
}

func findModel(sender httpSender, c credential, model string) (stepModel, bool) {
	want := strings.ToLower(strings.TrimSpace(model))
	look := func(models []stepModel) (stepModel, bool) {
		for _, item := range models {
			if item.ID == want {
				return item, true
			}
		}
		return stepModel{}, false
	}
	if item, ok := look(fallbackCatalogue); ok && !modelExcluded(want) {
		return item, true
	}
	models, err := fetchModels(sender, c, false)
	if err == nil {
		if item, ok := look(models); ok {
			return item, true
		}
	}
	models, err = fetchModels(sender, c, true)
	if err == nil {
		if item, ok := look(models); ok {
			return item, true
		}
	}
	return stepModel{}, false
}

func modelInfo(model stepModel) pluginapi.ModelInfo {
	modalities := []string{"text"}
	if model.Images {
		modalities = append(modalities, "image")
	}
	info := pluginapi.ModelInfo{
		ID:                         model.ID,
		Name:                       model.Name,
		DisplayName:                model.Name,
		Object:                     "model",
		OwnedBy:                    credentialProvider,
		Type:                       "chat",
		ContextLength:              model.Context,
		InputTokenLimit:            model.Context,
		OutputTokenLimit:           model.Output,
		MaxCompletionTokens:        model.Output,
		SupportedInputModalities:   modalities,
		SupportedOutputModalities:  []string{"text"},
		SupportedGenerationMethods: []string{"chat"},
		UserDefined:                true,
	}
	if len(model.Efforts) > 0 {
		info.Thinking = &pluginapi.ThinkingSupport{Levels: append([]string(nil), model.Efforts...)}
	}
	return info
}

func modelResponse(models []stepModel) pluginapi.ModelResponse {
	out := pluginapi.ModelResponse{Provider: credentialProvider, Models: make([]pluginapi.ModelInfo, 0, len(models))}
	for _, model := range models {
		out.Models = append(out.Models, modelInfo(model))
	}
	return out
}
