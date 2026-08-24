package main

import (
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
	out, model := prepareGrokProxyBody("responses", body, "gpt-5.5", XAIAccount{})
	if model != "grok-4.6" {
		t.Fatalf("model = %q, want grok-4.6", model)
	}
	var got struct {
		Model          string           `json:"model"`
		ClientMetadata any              `json:"client_metadata"`
		StreamOptions  any              `json:"stream_options"`
		Include        []string         `json:"include"`
		Input          []map[string]any `json:"input"`
		Tools          []struct {
			Type string `json:"type"`
			Name string `json:"name"`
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
	if len(got.Input) != 2 {
		t.Fatalf("input len = %d, want 2; body=%s", len(got.Input), out)
	}
	for _, item := range got.Input {
		if item["type"] == "reasoning" {
			t.Fatalf("reasoning input item was not dropped: %s", out)
		}
		if _, ok := item["encrypted_content"]; ok {
			t.Fatalf("encrypted_content was not stripped from input: %s", out)
		}
	}
	if len(got.Tools) != 2 {
		t.Fatalf("tools len = %d, want 2; body=%s", len(got.Tools), out)
	}
	if got.Tools[0].Type != "function" || got.Tools[1].Type != "web_search" {
		t.Fatalf("unexpected tools after filtering: %+v", got.Tools)
	}
}
