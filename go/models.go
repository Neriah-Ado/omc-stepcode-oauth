package main

import (
	"errors"
	"net/http"
	"regexp"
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

const (
	maxModelCount            = 512
	maxReasoningEfforts      = 8
	maxModelCacheEntries     = 256
	modelCacheTTL            = 10 * time.Minute
	modelCacheRetain         = time.Hour
	modelDiscoveryRetryAfter = 30 * time.Second
)

var fallbackCatalogue = []stepModel{
	{ID: "step-3.7-flash", Name: "Step 3.7 Flash", Context: 262144, Images: true, Reason: true, Efforts: []string{"low", "medium", "high"}},
	{ID: "step-router-v1", Name: "Step Router v1", Context: 262144, Reason: true},
	{ID: "step-3.5-flash-2603", Name: "Step 3.5 Flash 2603", Context: 262144, Reason: true, Efforts: []string{"low", "medium", "high"}},
	{ID: "step-3.5-flash", Name: "Step 3.5 Flash", Context: 262144, Reason: true, Efforts: []string{"low", "medium", "high"}},
	{ID: "step-5", Name: "Step 5", Context: 1024000, Output: 64000, Images: true, Reason: true, Efforts: []string{"low", "medium", "high", "xhigh", "max"}},
	{ID: "step-5-preview", Name: "Step 5 Preview", Context: 1024000, Output: 64000, Images: true, Reason: true, Efforts: []string{"low", "medium", "high"}},
}

var reasoningEffortPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

var modelCache struct {
	sync.Mutex
	items      map[string]modelCacheEntry
	flights    map[string]chan struct{}
	attempts   map[string]time.Time
	waiters    map[string]int
	generation uint64
}

type modelCacheEntry struct {
	At     time.Time
	Models []stepModel
}

func modelKey(c credential) string { return c.Profile + "\x00" + shortID(c.Access) }

func fetchModels(sender httpSender, c credential, force bool) ([]stepModel, error) {
	key := modelKey(c)
	now := time.Now()
	modelCache.Lock()
	if modelCache.items == nil {
		modelCache.items = map[string]modelCacheEntry{}
		modelCache.flights = map[string]chan struct{}{}
		modelCache.attempts = map[string]time.Time{}
		modelCache.waiters = map[string]int{}
	}
	generation := modelCache.generation
	if !force {
		if entry, ok := modelCache.items[key]; ok && now.Sub(entry.At) < modelCacheTTL {
			models := offerableModels(c, entry.Models)
			modelCache.Unlock()
			return models, nil
		}
	}
	if !force {
		if attempted, ok := modelCache.attempts[key]; ok && now.Sub(attempted) < modelDiscoveryRetryAfter {
			entry, stale := modelCache.items[key]
			if stale && now.Sub(entry.At) <= modelCacheRetain {
				models := offerableModels(c, entry.Models)
				modelCache.Unlock()
				return models, nil
			}
			if stale {
				delete(modelCache.items, key)
			}
			modelCache.Unlock()
			return nil, errors.New("StepCode model discovery is temporarily unavailable")
		}
	}
	if flight := modelCache.flights[key]; flight != nil {
		waitGeneration := generation
		modelCache.waiters[key]++
		modelCache.Unlock()
		<-flight
		modelCache.Lock()
		if waitGeneration == modelCache.generation {
			modelCache.waiters[key]--
		}
		if waitGeneration != modelCache.generation {
			modelCache.Unlock()
			return nil, errors.New("StepCode model discovery was reset")
		}
		entry, ok := modelCache.items[key]
		if ok && time.Since(entry.At) > modelCacheRetain {
			delete(modelCache.items, key)
			ok = false
		}
		modelCache.Unlock()
		if ok {
			return offerableModels(c, entry.Models), nil
		}
		return nil, errors.New("StepCode model discovery failed")
	}
	flight := make(chan struct{})
	modelCache.flights[key] = flight
	modelCache.Unlock()

	spec, _ := siteFor(c.Profile)
	headers := http.Header{"Authorization": {"Bearer " + c.Access}}
	raw, err := callJSON(sender, "GET", spec.openAIBase()+"/models", headers, nil)
	var models []stepModel
	if err == nil {
		models, err = parseStepModels(raw)
	}

	modelCache.Lock()
	if generation == modelCache.generation {
		delete(modelCache.flights, key)
		if _, exists := modelCache.attempts[key]; !exists && len(modelCache.attempts) >= maxModelCacheEntries*4 {
			oldestKey := ""
			var oldest time.Time
			for attemptKey, attempted := range modelCache.attempts {
				if oldestKey == "" || attempted.Before(oldest) {
					oldestKey, oldest = attemptKey, attempted
				}
			}
			if oldestKey != "" {
				delete(modelCache.attempts, oldestKey)
			}
		}
		if err == nil {
			pruneModelCacheLocked(time.Now())
			if _, exists := modelCache.items[key]; !exists && len(modelCache.items) >= maxModelCacheEntries {
				oldestKey := ""
				var oldest time.Time
				for cacheKey, entry := range modelCache.items {
					if oldestKey == "" || entry.At.Before(oldest) {
						oldestKey, oldest = cacheKey, entry.At
					}
				}
				if oldestKey != "" {
					delete(modelCache.items, oldestKey)
				}
			}
			modelCache.items[key] = modelCacheEntry{At: time.Now(), Models: models}
		} else {
			modelCache.attempts[key] = time.Now()
		}
	}
	close(flight)
	currentGeneration := modelCache.generation
	modelCache.Unlock()
	if generation != currentGeneration {
		return nil, errors.New("StepCode model discovery was reset")
	}

	if err != nil {
		modelCache.Lock()
		entry, stale := modelCache.items[key]
		if stale && time.Since(entry.At) > modelCacheRetain {
			delete(modelCache.items, key)
			stale = false
		}
		modelCache.Unlock()
		if stale {
			return offerableModels(c, entry.Models), nil
		}
		return nil, err
	}
	return offerableModels(c, models), nil
}

func pruneModelCacheLocked(now time.Time) {
	for key, entry := range modelCache.items {
		if now.Sub(entry.At) > modelCacheRetain {
			delete(modelCache.items, key)
		}
	}
	for key, attempted := range modelCache.attempts {
		if now.Sub(attempted) > modelCacheRetain {
			delete(modelCache.attempts, key)
		}
	}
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
	if answer.Data == nil {
		return nil, errors.New("StepCode returned an invalid model list")
	}
	if len(answer.Data) > maxModelCount {
		return nil, errors.New("StepCode returned too many models")
	}
	seen := map[string]bool{}
	out := make([]stepModel, 0, len(answer.Data))
	for _, item := range answer.Data {
		id := strings.ToLower(strings.TrimSpace(item.ID))
		if id == "" || seen[id] || modelExcluded(id) {
			continue
		}
		if !modelIDPattern.MatchString(id) {
			return nil, errors.New("StepCode returned an invalid model id")
		}
		if len(item.ReasoningEffortSupport) > maxReasoningEfforts {
			return nil, errors.New("StepCode returned too many reasoning efforts")
		}
		efforts := make([]string, 0, len(item.ReasoningEffortSupport))
		seenEfforts := map[string]struct{}{}
		for _, effort := range item.ReasoningEffortSupport {
			effort = strings.ToLower(strings.TrimSpace(effort))
			if !reasoningEffortPattern.MatchString(effort) {
				return nil, errors.New("StepCode returned an invalid reasoning effort")
			}
			if _, exists := seenEfforts[effort]; exists {
				continue
			}
			seenEfforts[effort] = struct{}{}
			efforts = append(efforts, effort)
		}
		if id != "step-explore" && item.ModelType != "" && item.ModelType != "大语言模型" && item.ModelType != "路由模型" {
			continue
		}
		seen[id] = true
		context := item.MaxInputTokens
		if context <= 0 {
			context = 262144
		}
		output := item.MaxOutputTokens
		if output < 0 {
			output = 0
		}
		out = append(out, stepModel{ID: id, Name: id, Context: context, Output: output, Images: item.EnableVisionInput, Reason: item.EnableReason || len(efforts) > 0, Efforts: efforts})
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
	if !modelIDPattern.MatchString(want) || modelExcluded(want) {
		return stepModel{}, false
	}
	look := func(models []stepModel) (stepModel, bool) {
		for _, item := range models {
			if item.ID == want {
				return item, true
			}
		}
		return stepModel{}, false
	}
	models, err := fetchModels(sender, c, false)
	if err == nil {
		if item, ok := look(models); ok {
			return item, true
		}
		models, err = fetchModels(sender, c, true)
		if item, ok := look(models); ok {
			return item, true
		}
		return stepModel{}, false
	}
	item, ok := look(fallbackCatalogue)
	return item, ok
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
