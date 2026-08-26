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
