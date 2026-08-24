package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

var geminiThoughtSignatures = struct {
	sync.Mutex
	byCallID map[string]string
}{byCallID: map[string]string{}}

type geminiPreparedRequest struct {
	Body  []byte
	Model string
	State *adapterState
}

func prepareGeminiProxyBody(reqProtocol string, body []byte, requestedModel string) geminiPreparedRequest {
	model := chooseGeminiModel(requestedModel)
	state := &adapterState{Tools: map[string]responseToolSpec{}}
	var src map[string]any
	if err := json.Unmarshal(body, &src); err != nil {
		return geminiPreparedRequest{Body: body, Model: model, State: state}
	}
	thirdParty := geminiIsThirdPartyModel(model)
	contents := geminiContentsFromResponses(src, thirdParty)
	tools := geminiToolsFromResponses(src["tools"], state)
	labels := map[string]any{"used_non_gemini_model": "false"}
	generationConfig := map[string]any{"maxOutputTokens": 65536, "thinkingConfig": map[string]any{"includeThoughts": true, "thinkingBudget": 4000}}
	if thirdParty {
		labels = map[string]any{
			"model_enum":               geminiModelEnum(model),
			"used_claude":              fmt.Sprintf("%t", strings.HasPrefix(strings.ToLower(model), "claude-")),
			"used_claude_conservative": fmt.Sprintf("%t", strings.HasPrefix(strings.ToLower(model), "claude-")),
			"used_non_gemini_model":    "true",
		}
		generationConfig = map[string]any{"maxOutputTokens": 64000, "thinkingConfig": map[string]any{"includeThoughts": true, "thinkingBudget": 1024}}
	}
	req := map[string]any{
		"contents":          contents,
		"systemInstruction": map[string]any{"role": "user", "parts": []any{map[string]any{"text": geminiAsString(src["instructions"])}}},
		"generationConfig":  generationConfig,
		"labels":            labels,
		"sessionId":         fallback(geminiAsString(src["conversation_id"]), geminiAsString(src["session_id"])),
	}
	if len(tools) > 0 {
		req["tools"] = []any{map[string]any{"functionDeclarations": tools}}
	} else {
		req["tools"] = []any{}
	}
	outer := map[string]any{"project": "aicode-consumers", "requestId": fmt.Sprintf("agent/%d/%s/1", time.Now().UnixMilli(), randID()), "request": req, "model": model, "userAgent": "antigravity", "requestType": "agent"}
	out, err := json.Marshal(outer)
	if err != nil {
		return geminiPreparedRequest{Body: body, Model: model, State: state}
	}
	return geminiPreparedRequest{Body: out, Model: model, State: state}
}

func chooseGeminiModel(requested string) string {
	r := strings.TrimSpace(requested)
	lower := strings.ToLower(r)
	if strings.HasPrefix(lower, "gemini-") || strings.HasPrefix(lower, "claude-") || strings.HasPrefix(lower, "gpt-oss-") {
		return r
	}
	return "gemini-3.7-flash-medium"
}

func geminiIsThirdPartyModel(model string) bool {
	lower := strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(lower, "claude-") || strings.HasPrefix(lower, "gpt-oss-")
}

func geminiModelEnum(model string) string {
	lower := strings.ToLower(strings.TrimSpace(model))
	if strings.HasPrefix(lower, "claude-") {
		return "MODEL_PLACEHOLDER_M26"
	}
	if strings.HasPrefix(lower, "gpt-oss-") {
		return "MODEL_PLACEHOLDER_M26"
	}
	return "MODEL_PLACEHOLDER_M299"
}

func geminiAsString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func geminiContentsFromResponses(src map[string]any, thirdParty bool) []any {
	arr, _ := src["input"].([]any)
	out := []any{}
	callNames := map[string]string{}
	for _, it := range arr {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		typ := geminiAsString(m["type"])
		role := geminiAsString(m["role"])
		switch typ {
		case "message":
			text := geminiResponsesContentText(m["content"])
			if strings.TrimSpace(text) == "" {
				continue
			}
			gr := "user"
			if role == "assistant" {
				gr = "model"
			}
			out = append(out, map[string]any{"role": gr, "parts": []any{map[string]any{"text": text}}})
		case "function_call", "custom_tool_call":
			name := geminiAsString(m["name"])
			args := map[string]any{}
			if typ == "custom_tool_call" {
				args["input"] = geminiAsString(m["input"])
			} else {
				_ = json.Unmarshal([]byte(geminiAsString(m["arguments"])), &args)
			}
			id := geminiAsString(m["call_id"])
			if id == "" {
				id = geminiAsString(m["id"])
			}
			if id != "" && name != "" {
				callNames[id] = name
			}
			part := map[string]any{"functionCall": map[string]any{"id": id, "name": name, "args": args}}
			if sig := geminiThoughtSignatureForCall(id); sig != "" {
				part["thoughtSignature"] = sig
			}
			out = append(out, map[string]any{"role": "model", "parts": []any{part}})
		case "function_call_output", "custom_tool_call_output":
			id := geminiAsString(m["call_id"])
			outText := geminiAsString(m["output"])
			name := geminiAsString(m["name"])
			if name == "" {
				name = callNames[id]
			}
			role := "model"
			if thirdParty {
				role = "user"
			}
			out = append(out, map[string]any{"role": role, "parts": []any{map[string]any{"functionResponse": map[string]any{"id": id, "name": name, "response": map[string]any{"output": outText}}}}})
		case "reasoning":
			continue
		}
	}
	if len(out) == 0 {
		out = append(out, map[string]any{"role": "user", "parts": []any{map[string]any{"text": ""}}})
	}
	return out
}

func geminiResponsesContentText(v any) string {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		parts := []string{}
		for _, p := range c {
			if m, ok := p.(map[string]any); ok {
				if t := geminiAsString(m["text"]); t != "" {
					parts = append(parts, t)
				}
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

func geminiToolsFromResponses(raw any, state *adapterState) []any {
	arr, _ := raw.([]any)
	out := []any{}
	for _, t := range arr {
		m, ok := t.(map[string]any)
		if !ok {
			continue
		}
		typ := geminiAsString(m["type"])
		name := geminiAsString(m["name"])
		if name == "" {
			continue
		}
		spec := responseToolSpec{Type: typ, Name: name}
		state.Tools[name] = spec
		params := m["parameters"]
		if params == nil {
			if pf, ok := m["input_format"].(map[string]any); ok {
				params = pf["schema"]
			}
		}
		if params == nil {
			params = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		out = append(out, map[string]any{"name": name, "description": geminiAsString(m["description"]), "parameters": params})
	}
	return out
}

func convertGeminiSSEToResponses(body, model string, state *adapterState, stream bool) string {
	c := parseGeminiSSE(body)
	if stream {
		return emitResponsesSSE(c, model, state)
	}
	return emitResponsesJSON(c, model, state)
}

func parseGeminiSSE(body string) chatCompletion {
	var c chatCompletion
	calls := []chatToolCall{}
	sc := bufio.NewScanner(strings.NewReader(body))
	sc.Buffer(make([]byte, 1024), 32*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		var ev struct {
			Response struct {
				Candidates []struct {
					Content struct {
						Parts []struct {
							Text         string `json:"text"`
							FunctionCall *struct {
								ID   string         `json:"id"`
								Name string         `json:"name"`
								Args map[string]any `json:"args"`
							} `json:"functionCall"`
							Thought          bool   `json:"thought"`
							ThoughtSignature string `json:"thoughtSignature"`
						} `json:"parts"`
					} `json:"content"`
				} `json:"candidates"`
				Usage struct {
					Prompt     int `json:"promptTokenCount"`
					Candidates int `json:"candidatesTokenCount"`
					Total      int `json:"totalTokenCount"`
					Thoughts   int `json:"thoughtsTokenCount"`
				} `json:"usageMetadata"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			continue
		}
		if ev.Response.Usage.Total > 0 {
			c.Usage = chatUsage{Input: ev.Response.Usage.Prompt, Output: ev.Response.Usage.Candidates, Total: ev.Response.Usage.Total, Reasoning: ev.Response.Usage.Thoughts}
		}
		for _, cand := range ev.Response.Candidates {
			for _, p := range cand.Content.Parts {
				if p.FunctionCall != nil {
					b, _ := json.Marshal(p.FunctionCall.Args)
					if p.FunctionCall.ID != "" && p.ThoughtSignature != "" {
						geminiRememberThoughtSignature(p.FunctionCall.ID, p.ThoughtSignature)
					}
					calls = append(calls, chatToolCall{ID: p.FunctionCall.ID, Name: p.FunctionCall.Name, Arguments: string(b), ThoughtSignature: p.ThoughtSignature})
				} else if p.Text != "" {
					if p.Thought {
						c.Reasoning += p.Text
					} else {
						c.Text += p.Text
					}
				}
			}
		}
	}
	c.ToolCalls = calls
	return c
}

func geminiRememberThoughtSignature(callID, sig string) {
	callID = strings.TrimSpace(callID)
	sig = strings.TrimSpace(sig)
	if callID == "" || sig == "" {
		return
	}
	geminiThoughtSignatures.Lock()
	defer geminiThoughtSignatures.Unlock()
	geminiThoughtSignatures.byCallID[callID] = sig
}

func geminiThoughtSignatureForCall(callID string) string {
	callID = strings.TrimSpace(callID)
	if callID == "" {
		return ""
	}
	geminiThoughtSignatures.Lock()
	defer geminiThoughtSignatures.Unlock()
	return geminiThoughtSignatures.byCallID[callID]
}
