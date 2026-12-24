package main

import (
	_ "embed"
	"net/http"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	pluginLogo     = "logo.png"
	resourcePrefix = "/v0/resource/plugins/" + pluginID + "/"
)

//go:embed assets/omc.json
var descriptor []byte

//go:embed assets/logo.png
var logo []byte

func resourceAssetURL(name string) string { return resourcePrefix + name }

func handleManagementResource(req pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	if req.Method != "GET" {
		return pluginapi.ManagementResponse{StatusCode: http.StatusMethodNotAllowed, Headers: http.Header{"Allow": []string{"GET"}}}, nil
	}
	var body []byte
	var contentType string
	switch req.Path {
	case resourcePrefix + pluginLogo:
		body, contentType = logo, "image/png"
	case resourcePrefix + "omc.json":
		body, contentType = descriptor, "application/json; charset=utf-8"
	default:
		return pluginapi.ManagementResponse{StatusCode: http.StatusNotFound}, nil
	}
	headers := http.Header{
		"Content-Type":            []string{contentType},
		"X-Content-Type-Options":  []string{"nosniff"},
		"Content-Security-Policy": []string{"default-src 'none'; frame-ancestors 'none'; sandbox"},
		"Cache-Control":           []string{"public, max-age=300"},
	}
	return pluginapi.ManagementResponse{StatusCode: http.StatusOK, Headers: headers, Body: body}, nil
}
