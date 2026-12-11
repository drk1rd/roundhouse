package proxy

import (
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/drk1rd/roundhouse/internal/provider"
)

// badReply checks a successful non-streaming reply against the model's
// fail_over_on list. A reply that fails a check moves on to the next target
// like an upstream error; the client never sees it.
//
//   - empty_reply: no text and no tool call (chat and Anthropic messages)
//   - invalid_json: the request asked for JSON (response_format json_object
//     or json_schema) and the text doesn't parse (chat)
func badReply(endpoint string, checks []string, req, reply []byte) *provider.Error {
	if len(checks) == 0 {
		return nil
	}
	text, tools, ok := replyText(endpoint, reply)
	if !ok {
		return nil
	}
	if slices.Contains(checks, "empty_reply") && strings.TrimSpace(text) == "" && !tools {
		return &provider.Error{Class: provider.ClassBadReply, Status: 200, Message: "upstream returned an empty reply"}
	}
	if slices.Contains(checks, "invalid_json") && endpoint == "chat" && !tools {
		switch gjson.GetBytes(req, "response_format.type").Str {
		case "json_object", "json_schema":
			if !gjson.Valid(stripFence(text)) {
				return &provider.Error{Class: provider.ClassBadReply, Status: 200, Message: "upstream reply is not the JSON the request asked for"}
			}
		}
	}
	return nil
}

// replyText extracts the reply text and whether it called a tool.
func replyText(endpoint string, b []byte) (text string, tools, ok bool) {
	switch endpoint {
	case "chat":
		m := gjson.GetBytes(b, "choices.0.message")
		if !m.Exists() {
			return "", false, false
		}
		return m.Get("content").String(), len(m.Get("tool_calls").Array()) > 0, true
	case "messages":
		var sb strings.Builder
		gjson.GetBytes(b, "content").ForEach(func(_, c gjson.Result) bool {
			switch c.Get("type").Str {
			case "text":
				sb.WriteString(c.Get("text").Str)
			case "tool_use":
				tools = true
			}
			return true
		})
		return sb.String(), tools, true
	}
	return "", false, false
}

// stripFence removes a ```json ... ``` wrapper some models add.
func stripFence(s string) string {
	s = strings.TrimSpace(s)
	if rest, ok := strings.CutPrefix(s, "```"); ok {
		if i := strings.IndexByte(rest, '\n'); i >= 0 {
			rest = rest[i+1:]
		}
		s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "```"))
	}
	return s
}
