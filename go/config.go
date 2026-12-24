package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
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
	maxExcludedModels  = 256
	maxExcludeRawBytes = 64 << 10
	maxConfigBytes     = 1 << 20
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
	Site           string   `yaml:"site"`
	MaxConcurrency int      `yaml:"max_concurrency"`
	AppVersion     string   `yaml:"app_version"`
	CLIVersion     string   `yaml:"cli_version"`
	ExcludeModels  []string `yaml:"exclude_models"`
	excluded       map[string]struct{}
}

type configDocument struct {
	Site           string    `yaml:"site"`
	MaxConcurrency yaml.Node `yaml:"max_concurrency"`
	AppVersion     string    `yaml:"app_version"`
	CLIVersion     string    `yaml:"cli_version"`
	ExcludeModels  []string  `yaml:"exclude_models"`
}

var configState struct {
	sync.RWMutex
	value pluginConfig
}

func init() {
	configState.value = defaultConfig()
}

func defaultConfig() pluginConfig {
	return pluginConfig{
		Site:           sitePlan,
		MaxConcurrency: 3,
		AppVersion:     defaultAppVersion,
		CLIVersion:     defaultCLIVersion,
		ExcludeModels:  []string{},
		excluded:       map[string]struct{}{},
	}
}

func getConfig() pluginConfig {
	configState.RLock()
	defer configState.RUnlock()
	return configState.value
}

func configure(raw []byte) error {
	if len(raw) == 0 {
		publishConfig(defaultConfig())
		return nil
	}
	if len(raw) > maxConfigBytes {
		return errors.New("plugin configuration is too large")
	}
	cfg := defaultConfig()
	var document configDocument
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	if err := decoder.Decode(&document); err != nil {
		return errors.New("invalid plugin configuration")
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("plugin configuration must contain one YAML document")
	}
	cfg.Site = document.Site
	if document.AppVersion != "" {
		cfg.AppVersion = document.AppVersion
	}
	if document.CLIVersion != "" {
		cfg.CLIVersion = document.CLIVersion
	}
	if document.ExcludeModels != nil {
		cfg.ExcludeModels = document.ExcludeModels
	}
	if document.MaxConcurrency.Kind != 0 {
		if document.MaxConcurrency.Tag != "!!int" {
			return errors.New("max_concurrency must be an integer")
		}
		if err := document.MaxConcurrency.Decode(&cfg.MaxConcurrency); err != nil {
			return errors.New("max_concurrency must be an integer")
		}
	}
	if cfg.Site == "" {
		cfg.Site = sitePlan
	}
	cfg.Site = strings.ToLower(strings.TrimSpace(cfg.Site))
	if _, ok := siteFor(cfg.Site); !ok {
		return errors.New("site must be step_plan or step_plan_oversea")
	}
	if cfg.MaxConcurrency < 1 || cfg.MaxConcurrency > 100 {
		return errors.New("max_concurrency must be between 1 and 100")
	}
	var err error
	if cfg.AppVersion, err = cleanVersion(cfg.AppVersion, "app_version"); err != nil {
		return err
	}
	if cfg.CLIVersion, err = cleanVersion(cfg.CLIVersion, "cli_version"); err != nil {
		return err
	}
	if cfg.ExcludeModels, err = cleanModelList(cfg.ExcludeModels); err != nil {
		return err
	}
	cfg.excluded = make(map[string]struct{}, len(cfg.ExcludeModels))
	for _, id := range cfg.ExcludeModels {
		cfg.excluded[id] = struct{}{}
	}
	publishConfig(cfg)
	return nil
}

var modelIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)
var versionPattern = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)*(?:[-+_][0-9A-Za-z.-]+)?$`)

func cleanVersion(value, field string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 32 {
		return "", fmt.Errorf("%s must be a version string of at most 32 characters", field)
	}
	if !versionPattern.MatchString(value) {
		return "", fmt.Errorf("%s must be a version string", field)
	}
	return value, nil
}

func cleanModelList(values []string) ([]string, error) {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, raw := range values {
		if len(raw) > maxExcludeRawBytes {
			return nil, errors.New("exclude_models configuration is too large")
		}
		for _, part := range strings.Split(raw, ",") {
			id := strings.ToLower(strings.TrimSpace(part))
			if id == "" {
				continue
			}
			if !modelIDPattern.MatchString(id) {
				return nil, fmt.Errorf("exclude_models entry %q is not a model id", part)
			}
			if _, ok := seen[id]; ok {
				continue
			}
			if len(out) >= maxExcludedModels {
				return nil, fmt.Errorf("exclude_models may contain at most %d ids", maxExcludedModels)
			}
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	return out, nil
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
	cfg := getConfig()
	if _, ok := cfg.excluded[want]; ok {
		return true
	}
	for _, item := range cfg.ExcludeModels {
		if item == want {
			return true
		}
	}
	return false
}
