package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestPrepareGrokProxyBodyFiltersUnsupportedResponseTools(t *testing.T) {
	body := []byte(`{
		"model":"gpt-5.5",
		"client_metadata":{"x":1},
		"stream_options":{"include_usage":true},
		"include":["reasoning.encrypted_content","message.input_image.image_url"],
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"你好"}]},
			{"type":"reasoning","id":"rs_1","summary":[],"content":null,"encrypted_content":"bad-compact-blob"},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"你好"}],"encrypted_content":"unexpected"}
		],
		"tools":[
			{"type":"function","name":"exec_command"},
			{"type":"custom","name":"apply_patch"},
			{"type":"tool_search"},
			{"type":"web_search"}
		],
		"tool_choice":"auto"
	}`)
	out, model, state := prepareGrokProxyBody("responses", body, "gpt-5.5", XAIAccount{})
	if model != "grok-4.6" {
		t.Fatalf("model = %q, want grok-4.6", model)
	}
	if !state.CustomToolNames["apply_patch"] {
		t.Fatalf("apply_patch should be recorded as a converted custom tool: %#v", state.CustomToolNames)
	}
	var got struct {
		Model          string           `json:"model"`
		ClientMetadata any              `json:"client_metadata"`
		StreamOptions  any              `json:"stream_options"`
		Include        []string         `json:"include"`
		Input          []map[string]any `json:"input"`
		Tools          []struct {
			Type       string         `json:"type"`
			Name       string         `json:"name"`
			Parameters map[string]any `json:"parameters"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.ClientMetadata != nil || got.StreamOptions != nil {
		t.Fatalf("Codex-only fields were not stripped: %s", out)
	}
	if len(got.Include) != 1 || got.Include[0] != "message.input_image.image_url" {
		t.Fatalf("unexpected include after filtering: %#v; body=%s", got.Include, out)
	}
	// reasoning item 的 summary/content 都空,剥掉 encrypted_content 后为空 → 丢弃,只剩两条 message。
	if len(got.Input) != 2 {
		t.Fatalf("input len = %d, want 2; body=%s", len(got.Input), out)
	}
	for _, item := range got.Input {
		if item["type"] == "reasoning" {
			t.Fatalf("empty reasoning input item was not dropped: %s", out)
		}
		if _, ok := item["encrypted_content"]; ok {
			t.Fatalf("encrypted_content was not stripped from input: %s", out)
		}
	}
	// exec_command(function 保留) + apply_patch(custom→function) + web_search(保留);tool_search 删除。
	if len(got.Tools) != 3 {
		t.Fatalf("tools len = %d, want 3; body=%s", len(got.Tools), out)
	}
	if got.Tools[0].Type != "function" || got.Tools[0].Name != "exec_command" {
		t.Fatalf("tools[0] = %+v, want function exec_command", got.Tools[0])
	}
	if got.Tools[1].Type != "function" || got.Tools[1].Name != "apply_patch" {
		t.Fatalf("apply_patch was not converted to function: %+v", got.Tools[1])
	}
	if got.Tools[1].Parameters == nil || got.Tools[1].Parameters["properties"] == nil {
		t.Fatalf("converted apply_patch missing parameters.input schema: %s", out)
	}
	if got.Tools[2].Type != "web_search" {
		t.Fatalf("tools[2] = %+v, want web_search", got.Tools[2])
	}
}

func TestGrokRewriteFunctionCallBackToCustom(t *testing.T) {
	state := &adapterState{CustomToolNames: map[string]bool{"apply_patch": true}}
	// Grok 回的 apply_patch function_call(arguments 是 JSON 字符串)应还原成 custom_tool_call。
	block := []byte("event: response.output_item.done\n" +
		`data: {"type":"response.output_item.done","item":{"type":"function_call","call_id":"c1","name":"apply_patch","id":"fc_1","status":"completed","arguments":"{\"input\":\"*** Begin Patch\\n*** End Patch\"}"}}` + "\n\n")
	out := rewriteGrokEventBlock(block, state)
	if !bytes.Contains(out, []byte(`"type":"custom_tool_call"`)) {
		t.Fatalf("function_call was not rewritten to custom_tool_call: %s", out)
	}
	if !bytes.Contains(out, []byte(`"input":"*** Begin Patch\n*** End Patch"`)) {
		t.Fatalf("patch input not extracted into custom_tool_call.input: %s", out)
	}
	if bytes.Contains(out, []byte(`"arguments"`)) {
		t.Fatalf("arguments field should be gone after rewrite: %s", out)
	}
}

func TestGrokRewriteLeavesOtherToolsAlone(t *testing.T) {
	state := &adapterState{CustomToolNames: map[string]bool{"apply_patch": true}}
	block := []byte("event: response.output_item.done\n" +
		`data: {"type":"response.output_item.done","item":{"type":"function_call","call_id":"c2","name":"exec_command","arguments":"{\"cmd\":\"ls\"}"}}` + "\n\n")
	out := rewriteGrokEventBlock(block, state)
	if !bytes.Equal(out, block) {
		t.Fatalf("non-custom tool call should pass through unchanged:\n got=%s\nwant=%s", out, block)
	}
}

func TestFilterGrokResponseInputStripsNullContentInReasoning(t *testing.T) {
	raw := []byte(`[
		{
			"id": "rs_e43b0de4",
			"type": "reasoning",
			"content": null,
			"summary": [
				{"type": "summary_text", "text": "let me think"}
			],
			"encrypted_content": null
		},
		{
			"type": "message",
			"role": "user",
			"content": [{"type": "input_text", "text": "hello"}],
			"reasoning": null,
			"encrypted_content": null
		}
	]`)
	out, _, ok := filterGrokResponseInput(raw)
	if !ok {
		t.Fatal("expected filterGrokResponseInput to modify input")
	}
	var items []map[string]any
	if err := json.Unmarshal(out, &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}
	// 第一项: reasoning 项的 content: null 和 encrypted_content: null 必须被剥掉, 仅保留 summary
	reasoningItem := items[0]
	if _, hasContent := reasoningItem["content"]; hasContent {
		t.Fatalf("expected content: null to be stripped, got: %v", reasoningItem["content"])
	}
	if _, hasEncrypted := reasoningItem["encrypted_content"]; hasEncrypted {
		t.Fatalf("expected encrypted_content: null to be stripped, got: %v", reasoningItem["encrypted_content"])
	}
	summary, ok := reasoningItem["summary"].([]any)
	if !ok || len(summary) != 1 {
		t.Fatalf("expected summary to be preserved, got %v", reasoningItem["summary"])
	}

	// 第二项: message 项的 reasoning: null 和 encrypted_content: null 必须被剥掉
	messageItem := items[1]
	if _, hasReasoning := messageItem["reasoning"]; hasReasoning {
		t.Fatalf("expected reasoning: null to be stripped from message, got: %v", messageItem["reasoning"])
	}
	if _, hasEncrypted := messageItem["encrypted_content"]; hasEncrypted {
		t.Fatalf("expected encrypted_content to be stripped from message, got: %v", messageItem["encrypted_content"])
	}
}

func TestPrepareGrokProxyBodyExtractsAdditionalTools(t *testing.T) {
	body := []byte(`{
		"model":"gpt-5.6-terra",
		"input":[
			{"type":"additional_tools","tools":[
				{
					"type":"namespace",
					"name":"functions",
					"tools":[
						{"type":"custom","name":"exec","description":"Run JavaScript code"}
					]
				}
			]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}
		]
	}`)
	out, model, state := prepareGrokProxyBody("responses", body, "gpt-5.6-terra", XAIAccount{})
	if model != "grok-4.6" {
		t.Fatalf("model = %q, want grok-4.6", model)
	}
	if !state.CustomToolNames["exec"] {
		t.Fatalf("exec tool was not registered: %#v", state.CustomToolNames)
	}
	var got struct {
		Input []map[string]any `json:"input"`
		Tools []struct {
			Type string `json:"type"`
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Input) != 1 || got.Input[0]["type"] != "message" {
		t.Fatalf("additional_tools was not stripped from input: %s", out)
	}
	if len(got.Tools) != 1 || got.Tools[0].Name != "exec" || got.Tools[0].Type != "function" {
		t.Fatalf("exec tool was not extracted to tools: %s", out)
	}
}

