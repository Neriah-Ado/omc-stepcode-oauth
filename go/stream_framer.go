package main

import (
	"bytes"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// The upstream Step Plan Messages endpoint answers a streaming request with
// Anthropic SSE events: an "event:" line naming the event type, then a "data:"
// line carrying the JSON body, then a blank line.
//
// CPA's cross-format stream converter (Claude -> OpenAI, Claude -> Gemini) only
// parses a chunk that starts at byte zero with "data:" and holds exactly one
// event, so an upstream frame forwarded verbatim is dropped by the converter and
// the client sees an empty stream. A Messages-native client consumes the
// upstream SSE untouched, so those frames must stay as they are.
//
// streamFramer therefore has two modes. In data mode it rebuilds every upstream
// event as a single "data: <json>\n\n" payload, which both the host converter
// and the host's own SSE deframer accept. In raw mode it forwards the upstream
// bytes unchanged, which is what a Messages-native client expects.
type streamFramer struct {
	pending  []byte
	dataOnly bool
}

// next returns the payloads a chunk completes. In raw mode the chunk is
// returned as it arrived, so no upstream bytes are reordered or dropped.
func (f *streamFramer) next(chunk []byte) [][]byte {
	if !f.dataOnly {
		if len(chunk) == 0 {
			return nil
		}
		return [][]byte{chunk}
	}
	f.pending = bytes.ReplaceAll(append(f.pending, chunk...), []byte("\r\n"), []byte("\n"))
	var frames [][]byte
	for {
		index := bytes.Index(f.pending, []byte("\n\n"))
		if index < 0 {
			return frames
		}
		if frame := streamDataFrame(f.pending[:index]); frame != nil {
			frames = append(frames, frame)
		}
		f.pending = f.pending[index+2:]
	}
}

// flush releases a trailing event the upstream ended without a blank line.
func (f *streamFramer) flush() [][]byte {
	if !f.dataOnly || len(f.pending) == 0 {
		return nil
	}
	frame := streamDataFrame(f.pending)
	f.pending = nil
	if frame == nil {
		return nil
	}
	return [][]byte{frame}
}

// streamDataFrame rebuilds one SSE event as a single "data:" payload. The
// upstream event name is dropped: the JSON body carries the same event type in
// its "type" field, and the host converter reads that field, not the SSE event
// line.
func streamDataFrame(event []byte) []byte {
	var data []byte
	for _, line := range bytes.Split(event, []byte("\n")) {
		line = bytes.TrimSuffix(line, []byte("\r"))
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		if len(data) > 0 {
			data = append(data, '\n')
		}
		data = append(data, bytes.TrimSpace(line[len("data:"):])...)
	}
	if len(data) == 0 {
		return nil
	}
	return append(append([]byte("data: "), data...), '\n', '\n')
}

// dataFramedChunks reports whether stream chunks must be re-framed as one
// "data:" payload per upstream event. CPA rewrites SourceFormat to this
// plugin's own input format, so the client protocol is read from the request
// path the host records: a Messages client consumes the upstream SSE untouched,
// while every other client is converted by a host converter that only parses a
// chunk beginning at byte zero with "data:" and holding exactly one event.
//
// A request without a recorded path cannot be identified, so it is framed: the
// converted clients need it, and a Messages client still reads the event type
// from the JSON body.
func dataFramedChunks(req pluginapi.ExecutorRequest) bool {
	path := strings.ToLower(strings.TrimSpace(requestPath(req)))
	if path == "" {
		return true
	}
	return !strings.HasPrefix(path, "/v1/messages") && !strings.HasPrefix(path, "/v8/messages")
}

func requestPath(req pluginapi.ExecutorRequest) string {
	if req.Metadata == nil {
		return ""
	}
	path, _ := req.Metadata["request_path"].(string)
	return path
}
