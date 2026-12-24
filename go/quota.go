package main

import (
	"fmt"
	"math"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type usageSnapshot struct {
	SchemaVersion int    `json:"schema_version"`
	Scope         string `json:"scope"`
	Account       struct {
		ID string `json:"id"`
	} `json:"account"`
	Plan struct {
		State        string `json:"state"`
		Family       string `json:"family"`
		Name         string `json:"name"`
		Subscription *struct {
			ID          string `json:"id"`
			ExpiresAtMS int64  `json:"expires_at_ms"`
		} `json:"subscription"`
	} `json:"plan"`
	Quota struct {
		State   string `json:"state"`
		Allowed bool   `json:"allowed"`
		Reason  string `json:"reason"`
		Windows []struct {
			ID          string  `json:"id"`
			Limited     bool    `json:"limited"`
			UsedPercent float64 `json:"used_percent"`
			ResetsAtMS  int64   `json:"resets_at_ms"`
		} `json:"windows"`
		CreditBuckets []struct {
			Type        string  `json:"type"`
			Total       string  `json:"total"`
			Remaining   string  `json:"remaining"`
			UsedPercent float64 `json:"used_percent"`
			ResetsAtMS  int64   `json:"resets_at_ms"`
			ExpiresAtMS int64   `json:"expires_at_ms"`
		} `json:"credit_buckets"`
	} `json:"quota"`
}

const (
	maxCreditBuckets = 128
	maxQuotaWindows  = 128
	maxCreditChars   = 128
)

var creditPattern = regexp.MustCompile(`^(?:0|[1-9][0-9]*)(?:\.[0-9]{1,8})?$`)

func quotaDescription() pluginapi.QuotaDescribeResponse {
	return pluginapi.QuotaDescribeResponse{SupportedProviders: []string{credentialProvider}, DisplayName: "StepCode", SupportsReset: false}
}

func quotaReset() pluginapi.QuotaResetResponse {
	return pluginapi.QuotaResetResponse{Success: false, Message: "StepCode quota resets on the provider side"}
}

func quotaFetch(req pluginapi.QuotaFetchRequest, sender httpSender) (pluginapi.QuotaFetchResponse, error) {
	var out pluginapi.QuotaFetchResponse
	c, err := readCredential(req.StorageJSON)
	if err != nil {
		return out, pluginabiError("invalid_auth", "invalid StepCode credential", http.StatusUnauthorized)
	}
	spec, _ := siteFor(c.Profile)
	headers := http.Header{"Authorization": {"Bearer " + c.Access}}
	raw, err := callJSON(sender, "GET", spec.openAIBase()+"/usage", headers, nil)
	if err != nil {
		if statusOf(err) == http.StatusUnauthorized {
			return out, pluginabiError("invalid_auth", "StepCode sign-in has expired; sign in again", http.StatusUnauthorized)
		}
		if statusOf(err) == http.StatusForbidden {
			return out, pluginabiError("forbidden", "StepCode denied the usage request", http.StatusForbidden)
		}
		return out, pluginabiError("usage_error", "StepCode usage query failed", http.StatusBadGateway)
	}
	var usage usageSnapshot
	if decodeObject(raw, &usage) != nil || usage.SchemaVersion != 1 {
		return out, pluginabiError("usage_error", "StepCode returned an invalid usage snapshot", http.StatusBadGateway)
	}
	if len(usage.Quota.CreditBuckets) > maxCreditBuckets || len(usage.Quota.Windows) > maxQuotaWindows {
		return out, pluginabiError("usage_error", "StepCode returned an excessive usage snapshot", http.StatusBadGateway)
	}
	planName := usage.Plan.Name
	if planName == "" {
		planName = usage.Plan.Family
	}
	if planName == "" {
		planName = "Step Plan"
	}
	out.Subscription = &pluginapi.QuotaSubscription{Plan: cleanQuotaText(planName, 256), TierName: spec.Name}
	group := pluginapi.QuotaGroup{DisplayName: spec.Name}
	for _, bucket := range usage.Quota.CreditBuckets {
		bucketType := cleanQuotaText(bucket.Type, 128)
		if bucketType == "" {
			bucketType = "Credits"
		}
		if !validCredit(bucket.Total) || !validCredit(bucket.Remaining) {
			return out, pluginabiError("usage_error", "StepCode returned an invalid credit amount", http.StatusBadGateway)
		}
		total := parseCredit(bucket.Total)
		remaining := parseCredit(bucket.Remaining)
		fraction := 0.0
		if total.Sign() > 0 {
			value, _ := new(big.Rat).Quo(remaining, total).Float64()
			fraction = math.Max(0, math.Min(1, value))
		}
		item := pluginapi.QuotaBucket{
			Window:            bucketType,
			RemainingFraction: fraction,
			Description:       fmt.Sprintf("%s / %s credits left", formatCredit(remaining), formatCredit(total)),
		}
		if bucket.ResetsAtMS > 0 {
			item.ResetTime = formatQuotaTime(bucket.ResetsAtMS)
		}
		if expiry := formatQuotaTime(bucket.ExpiresAtMS); expiry != "" {
			item.Description += "; expires " + expiry
		}
		group.Buckets = append(group.Buckets, item)
		value, _ := remaining.Float64()
		key := bucketType
		out.Summary = append(out.Summary, pluginapi.QuotaMetric{Key: key, Label: key, Value: value, Unit: "credits", Format: "number"})
	}
	for _, window := range usage.Quota.Windows {
		windowID := cleanQuotaText(window.ID, 128)
		if windowID == "" {
			continue
		}
		used := math.Max(0, math.Min(100, window.UsedPercent))
		item := pluginapi.QuotaBucket{
			Window:            windowID,
			RemainingFraction: 1 - used/100,
			Description:       fmt.Sprintf("%.1f%% used", used),
		}
		if window.ResetsAtMS > 0 {
			item.ResetTime = formatQuotaTime(window.ResetsAtMS)
		}
		group.Buckets = append(group.Buckets, item)
	}
	if len(group.Buckets) == 0 {
		group.Buckets = append(group.Buckets, pluginapi.QuotaBucket{Window: "Credits", Description: "0 credits left"})
	}
	out.Groups = append(out.Groups, group)
	return out, nil
}

func parseCredit(value string) *big.Rat {
	value = strings.TrimSpace(value)
	if !validCredit(value) {
		return new(big.Rat)
	}
	parsed, ok := new(big.Rat).SetString(value)
	if !ok {
		return new(big.Rat)
	}
	return parsed
}

func validCredit(value string) bool {
	value = strings.TrimSpace(value)
	return value != "" && len(value) <= maxCreditChars && creditPattern.MatchString(value)
}

func cleanQuotaText(value string, limit int) string {
	var out strings.Builder
	count := 0
	for _, r := range strings.TrimSpace(value) {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			continue
		}
		if count >= limit {
			break
		}
		out.WriteRune(r)
		count++
	}
	return out.String()
}

func formatQuotaTime(ms int64) string {
	if ms <= 0 {
		return ""
	}
	value := time.UnixMilli(ms).UTC()
	if value.Year() < 0 || value.Year() > 9999 {
		return ""
	}
	return value.Format(time.RFC3339)
}

func formatCredit(value *big.Rat) string {
	if value.IsInt() {
		return value.Num().String()
	}
	return strings.TrimRight(strings.TrimRight(value.FloatString(8), "0"), ".")
}

func pluginabiError(code, message string, status int) error {
	return &pluginabi.Error{Code: code, Message: message, HTTPStatus: status}
}
