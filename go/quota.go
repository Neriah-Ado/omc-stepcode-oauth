package main

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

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
		if statusOf(err) == http.StatusUnauthorized || statusOf(err) == http.StatusForbidden {
			return out, pluginabiError("invalid_auth", "StepCode sign-in has expired; sign in again", http.StatusUnauthorized)
		}
		return out, pluginabiError("usage_error", "StepCode usage query failed", http.StatusBadGateway)
	}
	var usage usageSnapshot
	if decodeObject(raw, &usage) != nil || usage.SchemaVersion != 1 {
		return out, pluginabiError("usage_error", "StepCode returned an invalid usage snapshot", http.StatusBadGateway)
	}
	planName := usage.Plan.Name
	if planName == "" {
		planName = usage.Plan.Family
	}
	if planName == "" {
		planName = "Step Plan"
	}
	out.Subscription = &pluginapi.QuotaSubscription{Plan: planName, TierName: spec.Name}
	group := pluginapi.QuotaGroup{DisplayName: spec.Name}
	for _, bucket := range usage.Quota.CreditBuckets {
		total, _ := strconv.ParseFloat(bucket.Total, 64)
		remaining, _ := strconv.ParseFloat(bucket.Remaining, 64)
		fraction := 0.0
		if total > 0 {
			fraction = math.Max(0, math.Min(1, remaining/total))
		}
		item := pluginapi.QuotaBucket{
			Window:            bucket.Type,
			RemainingFraction: fraction,
			Description:       fmt.Sprintf("%s / %s credits left", formatCredit(remaining), formatCredit(total)),
		}
		if bucket.ResetsAtMS > 0 {
			item.ResetTime = time.UnixMilli(bucket.ResetsAtMS).UTC().Format(time.RFC3339)
		}
		group.Buckets = append(group.Buckets, item)
		out.Summary = append(out.Summary, pluginapi.QuotaMetric{Key: bucket.Type, Label: bucket.Type, Value: remaining, Unit: "credits", Format: "number"})
	}
	if len(group.Buckets) == 0 {
		group.Buckets = append(group.Buckets, pluginapi.QuotaBucket{Window: "Credits", Description: "0 credits left"})
	}
	out.Groups = append(out.Groups, group)
	return out, nil
}

func formatCredit(value float64) string {
	if value == math.Trunc(value) {
		return strconv.FormatInt(int64(value), 10)
	}
	return strings.TrimRight(strings.TrimRight(strconv.FormatFloat(value, 'f', 2, 64), "0"), ".")
}

func pluginabiError(code, message string, status int) error {
	return &pluginabi.Error{Code: code, Message: message, HTTPStatus: status}
}
