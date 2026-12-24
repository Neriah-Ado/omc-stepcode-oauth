package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const maxSSEFrameBytes = 1 << 20

// streamFramer accepts LF, CRLF and CR line endings. Data mode rebuilds each
// event for hosts that need one data payload per chunk; raw mode preserves the
// original event bytes for Messages-native clients.
type streamFramer struct {
	pending   []byte
	scanPos   int
	lineEmpty bool
	dataOnly  bool
	failure   *pluginabi.Error
	sawData   bool
	completed bool
}

func (f *streamFramer) next(chunk []byte) [][]byte {
	if f.failure != nil {
		return nil
	}
	f.pending = append(f.pending, chunk...)
	var frames [][]byte
	for {
		end, ok := f.nextEventEnd(false)
		if !ok {
			break
		}
		event := f.pending[:end]
		if end > maxSSEFrameBytes {
			f.failFrame()
			return frames
		}
		f.pending = f.pending[end:]
		f.scanPos = 0
		f.lineEmpty = true
		if frame, failure := f.consumeEvent(event); failure != nil {
			f.failure = failure
			f.pending = nil
			return frames
		} else if frame != nil {
			frames = append(frames, frame)
		}
	}
	if len(f.pending) > maxSSEFrameBytes {
		f.failFrame()
	}
	return frames
}

func (f *streamFramer) flush() [][]byte {
	if f.failure != nil {
		return nil
	}
	var frames [][]byte
	for {
		end, ok := f.nextEventEnd(true)
		if !ok {
			break
		}
		event := f.pending[:end]
		if end > maxSSEFrameBytes {
			f.failFrame()
			return frames
		}
		f.pending = f.pending[end:]
		f.scanPos = 0
		f.lineEmpty = true
		if frame, failure := f.consumeEvent(event); failure != nil {
			f.failure = failure
			return frames
		} else if frame != nil {
			frames = append(frames, frame)
		}
	}
	if len(f.pending) > 0 {
		event := f.pending
		f.pending = nil
		if frame, failure := f.consumeEvent(event); failure != nil {
			f.failure = failure
		} else if frame != nil {
			frames = append(frames, frame)
		}
	}
	return frames
}

func (f *streamFramer) nextEventEnd(final bool) (int, bool) {
	for f.scanPos < len(f.pending) {
		b := f.pending[f.scanPos]
		switch b {
		case '\r':
			if f.scanPos+1 >= len(f.pending) && !final {
				return 0, false
			}
			if f.scanPos+1 < len(f.pending) && f.pending[f.scanPos+1] == '\n' {
				f.scanPos += 2
			} else {
				f.scanPos++
			}
			if f.lineEmpty {
				return f.scanPos, true
			}
			f.lineEmpty = true
		case '\n':
			f.scanPos++
			if f.lineEmpty {
				return f.scanPos, true
			}
			f.lineEmpty = true
		default:
			f.lineEmpty = false
			f.scanPos++
		}
	}
	return 0, false
}

func (f *streamFramer) consumeEvent(event []byte) ([]byte, *pluginabi.Error) {
	normalized := normalizeSSEEvent(event)
	data, eventName := streamEventData(normalized)
	if failure := classifyStreamError(eventName, data); failure != nil {
		return nil, failure
	}
	if len(data) > 0 {
		f.sawData = true
	}
	var payload struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(data, &payload) == nil && strings.EqualFold(payload.Type, "message_stop") {
		f.completed = true
	}
	if strings.EqualFold(eventName, "message_stop") {
		f.completed = true
	}
	if f.dataOnly {
		if len(data) == 0 {
			return nil, nil
		}
		var frame bytes.Buffer
		for _, line := range bytes.Split(data, []byte("\n")) {
			frame.WriteString("data: ")
			frame.Write(line)
			frame.WriteByte('\n')
		}
		frame.WriteByte('\n')
		return frame.Bytes(), nil
	}
	return event, nil
}

func (f *streamFramer) failFrame() {
	f.failure = pluginabi.NewError("upstream_error", "StepCode returned an oversized stream event", http.StatusBadGateway)
	f.pending = nil
}

func normalizeSSEEvent(event []byte) []byte {
	event = bytes.ReplaceAll(event, []byte("\r\n"), []byte("\n"))
	return bytes.ReplaceAll(event, []byte("\r"), []byte("\n"))
}

func streamEventData(event []byte) ([]byte, string) {
	var data []byte
	eventName := ""
	hasData := false
	for _, line := range bytes.Split(event, []byte("\n")) {
		if bytes.HasPrefix(line, []byte("event:")) {
			eventName = strings.TrimSpace(string(line[len("event:"):]))
		}
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		if hasData {
			data = append(data, '\n')
		}
		value := line[len("data:"):]
		if bytes.HasPrefix(value, []byte(" ")) {
			value = value[1:]
		}
		data = append(data, value...)
		hasData = true
	}
	return data, eventName
}

func classifyStreamError(eventName string, data []byte) *pluginabi.Error {
	var payload struct {
		Type    string          `json:"type"`
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
		Desc    string          `json:"desc"`
	}
	decoded := json.Unmarshal(data, &payload) == nil
	errorValue := bytes.TrimSpace(payload.Error)
	hasError := len(errorValue) > 0 && !bytes.Equal(errorValue, []byte("null"))
	if !strings.EqualFold(strings.TrimSpace(eventName), "error") && (!decoded || (!strings.EqualFold(payload.Type, "error") && !hasError)) {
		return nil
	}
	status := http.StatusBadGateway
	code := "upstream_error"
	message := "StepCode stream failed"
	var detail struct {
		Type    string `json:"type"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if len(payload.Error) > 0 {
		_ = json.Unmarshal(payload.Error, &detail)
	}
	kind := strings.ToLower(payload.Type + " " + detail.Type + " " + detail.Code)
	switch {
	case strings.Contains(kind, "authentication"), strings.Contains(kind, "unauthorized"):
		status, code, message = http.StatusUnauthorized, "invalid_auth", "StepCode credential was rejected; sign in again"
	case strings.Contains(kind, "permission"), strings.Contains(kind, "forbidden"):
		status, code, message = http.StatusForbidden, "forbidden", "StepCode denied this request"
	case strings.Contains(kind, "rate_limit"), strings.Contains(kind, "rate limit"):
		status, code, message = http.StatusTooManyRequests, pluginabi.ErrorCodeTransientRateLimit, "StepCode is limiting this request"
	case strings.Contains(kind, "invalid_request"), strings.Contains(kind, "request_too_large"):
		status, code, message = http.StatusBadRequest, pluginabi.ErrorCodeRequestScoped, "StepCode rejected the request"
	case strings.Contains(kind, "not_found"):
		status, code, message = http.StatusNotFound, "not_found", "StepCode resource was not found"
	case strings.Contains(kind, "overloaded"), strings.Contains(kind, "unavailable"):
		status, code, message = http.StatusServiceUnavailable, "upstream_error", "StepCode is temporarily unavailable"
	}
	return pluginabi.NewError(code, message, status)
}

// dataFramedChunks reports whether stream chunks must be re-framed as one
// "data:" payload per upstream event. CPA rewrites SourceFormat to this
// plugin's own input format, so the client protocol is read from the request
// path the host records: a Messages client consumes the upstream SSE untouched,
// while every other client is converted by a host converter that only parses a
// chunk beginning at byte zero with "data:" and holding exactly one event.
//
// When no path is recorded, explicit OpenAI or Gemini formats are framed for
// conversion. Anthropic or unknown formats stay raw because this plugin's
// native executor contract is Anthropic Messages.
func dataFramedChunks(req pluginapi.ExecutorRequest) bool {
	path := strings.ToLower(strings.TrimSpace(requestPath(req)))
	if path == "" {
		format := strings.ToLower(req.Format + " " + req.SourceFormat)
		if strings.Contains(format, "openai") || strings.Contains(format, "gemini") {
			return true
		}
		return false
	}
	if index := strings.IndexByte(path, '?'); index >= 0 {
		path = path[:index]
	}
	path = strings.TrimSuffix(path, "/")
	return path != "/v1/messages" && path != "/v8/messages"
}

func requestPath(req pluginapi.ExecutorRequest) string {
	if req.Metadata == nil {
		return ""
	}
	path, _ := req.Metadata["request_path"].(string)
	return path
}
