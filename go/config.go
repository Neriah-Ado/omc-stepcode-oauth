package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

const (
	pluginID           = "omc-stepcode-oauth"
	credentialProvider = "stepcode"
	sitePlan           = "step_plan"
	sitePlanOversea    = "step_plan_oversea"
	defaultAppVersion  = "1.4.2"
	defaultCLIVersion  = "1.4.2"
)

type siteSpec struct {
	ID       string
	Name     string
	APIBase  string
	AuthBase string
}

var siteSpecs = []siteSpec{
	{ID: sitePlan, Name: "Step Plan", APIBase: "https://api.stepfun.com/step_plan", AuthBase: "https://platform.stepfun.com"},
	{ID: sitePlanOversea, Name: "Step Plan Oversea", APIBase: "https://api.stepfun.ai/step_plan", AuthBase: "https://platform.stepfun.ai"},
}

type pluginConfig struct {
	Site             string   `yaml:"site"`
	MaxConcurrency   int      `yaml:"max_concurrency"`
	AppVersion       string   `yaml:"app_version"`
	CLIVersion       string   `yaml:"cli_version"`
	StepCodeAuthPath string   `yaml:"stepcode_auth_path"`
	ExcludeModels    []string `yaml:"exclude_models"`
}

var configState struct {
	sync.RWMutex
	value pluginConfig
}

func init() {
	configState.value = defaultConfig()
}

func defaultConfig() pluginConfig {
	home, _ := os.UserHomeDir()
	return pluginConfig{
		Site:             sitePlan,
		MaxConcurrency:   3,
		AppVersion:       defaultAppVersion,
		CLIVersion:       defaultCLIVersion,
		StepCodeAuthPath: filepath.Join(home, ".stepcode", "auth.json"),
		ExcludeModels:    []string{},
	}
}

func getConfig() pluginConfig {
	configState.RLock()
	defer configState.RUnlock()
	return configState.value
}

func configure(raw []byte) error {
	if len(raw) == 0 {
		configState.Lock()
		configState.value = defaultConfig()
		configState.Unlock()
		return nil
	}
	cfg := defaultConfig()
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return errors.New("invalid plugin configuration")
	}
	if cfg.Site == "" {
		cfg.Site = sitePlan
	}
	if _, ok := siteFor(cfg.Site); !ok {
		return errors.New("site must be step_plan or step_plan_oversea")
	}
	if cfg.MaxConcurrency <= 0 || cfg.MaxConcurrency > 100 {
		cfg.MaxConcurrency = 3
	}
	if cfg.AppVersion == "" {
		cfg.AppVersion = defaultAppVersion
	}
	if cfg.CLIVersion == "" {
		cfg.CLIVersion = defaultCLIVersion
	}
	if cfg.StepCodeAuthPath == "" {
		home, _ := os.UserHomeDir()
		cfg.StepCodeAuthPath = filepath.Join(home, ".stepcode", "auth.json")
	}
	configState.Lock()
	configState.value = cfg
	configState.Unlock()
	return nil
}

func siteFor(id string) (siteSpec, bool) {
	for _, spec := range siteSpecs {
		if spec.ID == strings.ToLower(strings.TrimSpace(id)) {
			return spec, true
		}
	}
	return siteSpec{}, false
}

func loginSite(provider string, metadata map[string]any, configured string) (siteSpec, error) {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "", pluginID:
	case sitePlan, sitePlanOversea:
		if spec, ok := siteFor(provider); ok {
			return spec, nil
		}
	default:
		return siteSpec{}, errors.New("unknown login entry: use step_plan or step_plan_oversea")
	}
	site := configured
	if raw, present := metadata["site"]; present {
		value, ok := raw.(string)
		if !ok {
			return siteSpec{}, errors.New("invalid login site")
		}
		site = strings.ToLower(strings.TrimSpace(value))
	}
	if site == "" {
		site = sitePlan
	}
	spec, ok := siteFor(site)
	if !ok {
		return siteSpec{}, errors.New("invalid login site")
	}
	return spec, nil
}

func (s siteSpec) openAIBase() string { return strings.TrimRight(s.APIBase, "/") + "/v1" }

func modelExcluded(id string) bool {
	want := strings.ToLower(strings.TrimSpace(id))
	for _, item := range getConfig().ExcludeModels {
		if strings.ToLower(strings.TrimSpace(item)) == want {
			return true
		}
	}
	return false
}
