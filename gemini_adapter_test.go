package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPrepareGeminiProxyBodyAndResponseConversion(t *testing.T) {
	body := []byte(`{"model":"gpt-5.5","instructions":"sys","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},{"type":"function_call","call_id":"call_1","name":"run_command","arguments":"{\"cmd\":\"pwd\"}"},{"type":"function_call_output","call_id":"call_1","output":"/tmp"}],"tools":[{"type":"function","name":"run_command","description":"run","parameters":{"type":"object","properties":{"cmd":{"type":"string"}}}}]}`)
	prep := prepareGeminiProxyBody("responses", body, "gpt-5.5")
	if prep.Model != "gemini-3.7-flash-medium" {
		t.Fatalf("model=%s", prep.Model)
	}
	var outer map[string]any
	if err := json.Unmarshal(prep.Body, &outer); err != nil {
		t.Fatal(err)
	}
	if outer["project"] != "aicode-consumers" {
		t.Fatalf("bad outer: %s", prep.Body)
	}
	req := outer["request"].(map[string]any)
	contents := req["contents"].([]any)
	last := contents[2].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)
	if last["name"] != "run_command" {
		t.Fatalf("function response name not preserved: %#v", last)
	}

	geminiSSE := `data: {"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]}}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5,"thoughtsTokenCount":1}}}` + "\n\n"
	out := convertGeminiSSEToResponses(geminiSSE, prep.Model, prep.State, true)
	if !strings.Contains(out, "response.completed") || !strings.Contains(out, "hello") || !strings.Contains(out, "\"total_tokens\":5") {
		t.Fatalf("bad responses sse: %s", out)
	}
}

func TestGeminiThoughtSignatureIsReplayedForToolHistory(t *testing.T) {
	geminiSSE := `data: {"response":{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"call_sig_1","name":"exec_command","args":{"cmd":"pwd"}},"thoughtSignature":"sig_abc"}]}}]}}` + "\n\n"
	_ = convertGeminiSSEToResponses(geminiSSE, "gemini-3.7-flash-medium", &adapterState{Tools: map[string]responseToolSpec{"exec_command": {Type: "function", Name: "exec_command"}}}, true)

	body := []byte(`{"model":"gpt-5.5","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},{"type":"function_call","call_id":"call_sig_1","name":"exec_command","arguments":"{\"cmd\":\"pwd\"}"},{"type":"function_call_output","call_id":"call_sig_1","output":"/tmp"}],"tools":[{"type":"function","name":"exec_command","parameters":{"type":"object","properties":{"cmd":{"type":"string"}}}}]}`)
	prep := prepareGeminiProxyBody("responses", body, "gemini-3.7-flash-medium")
	var outer map[string]any
	if err := json.Unmarshal(prep.Body, &outer); err != nil {
		t.Fatal(err)
	}
	req := outer["request"].(map[string]any)
	contents := req["contents"].([]any)
	callPart := contents[1].(map[string]any)["parts"].([]any)[0].(map[string]any)
	if callPart["thoughtSignature"] != "sig_abc" {
		t.Fatalf("thoughtSignature not replayed: %#v", callPart)
	}
}

func TestChooseGeminiModelAllowsAntigravityThirdPartyModels(t *testing.T) {
	for _, model := range []string{"gemini-3.7-flash-high", "claude-opus-4-6-thinking", "gpt-oss-120b-medium"} {
		if got := chooseGeminiModel(model); got != model {
			t.Fatalf("chooseGeminiModel(%q)=%q", model, got)
		}
	}
	if got := chooseGeminiModel("gpt-5.5"); got != "gemini-3.7-flash-medium" {
		t.Fatalf("fallback model=%q", got)
	}
}

func TestPrepareClaudeAntigravityBodyUsesThirdPartyProtocol(t *testing.T) {
	body := []byte(`{"model":"gpt-5.5","instructions":"sys","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},{"type":"function_call","call_id":"toolu_1","name":"search_web","arguments":"{\"query\":\"weather\"}"},{"type":"function_call_output","call_id":"toolu_1","output":"sunny"}],"tools":[{"type":"function","name":"search_web","parameters":{"type":"object","properties":{"query":{"type":"string"}}}}]}`)
	prep := prepareGeminiProxyBody("responses", body, "claude-opus-4-6-thinking")
	if prep.Model != "claude-opus-4-6-thinking" {
		t.Fatalf("model=%s", prep.Model)
	}
	var outer map[string]any
	if err := json.Unmarshal(prep.Body, &outer); err != nil {
		t.Fatal(err)
	}
	req := outer["request"].(map[string]any)
	labels := req["labels"].(map[string]any)
	if labels["used_claude"] != "true" || labels["used_claude_conservative"] != "true" || labels["used_non_gemini_model"] != "true" || labels["model_enum"] != "MODEL_PLACEHOLDER_M26" {
		t.Fatalf("bad labels: %#v", labels)
	}
	cfg := req["generationConfig"].(map[string]any)
	thinking := cfg["thinkingConfig"].(map[string]any)
	if cfg["maxOutputTokens"].(float64) != 64000 || thinking["thinkingBudget"].(float64) != 1024 {
		t.Fatalf("bad generationConfig: %#v", cfg)
	}
	contents := req["contents"].([]any)
	out := contents[2].(map[string]any)
	if out["role"] != "user" {
		t.Fatalf("claude functionResponse role=%#v", out)
	}
}

func TestPrepareClaudeCustomToolOutputEndsWithUserFunctionResponse(t *testing.T) {
	body := []byte(`{"model":"gpt-5.5","instructions":"sys","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"create skill"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Now let me write files."}]},{"type":"custom_tool_call","call_id":"toolu_patch","name":"apply_patch","input":"*** Begin Patch\n*** Add File: x\n+y\n*** End Patch\n"},{"type":"custom_tool_call_output","call_id":"toolu_patch","output":"apply_patch verification failed"}],"tools":[{"type":"custom","name":"apply_patch","description":"patch","input_format":{"type":"text"}}]}`)
	prep := prepareGeminiProxyBody("responses", body, "claude-opus-4-6-thinking")
	var outer map[string]any
	if err := json.Unmarshal(prep.Body, &outer); err != nil {
		t.Fatal(err)
	}
	req := outer["request"].(map[string]any)
	contents := req["contents"].([]any)
	last := contents[len(contents)-1].(map[string]any)
	if last["role"] != "user" {
		t.Fatalf("last role=%#v contents=%#v", last["role"], contents)
	}
	part := last["parts"].([]any)[0].(map[string]any)
	resp := part["functionResponse"].(map[string]any)
	if resp["name"] != "apply_patch" || resp["id"] != "toolu_patch" {
		t.Fatalf("bad custom functionResponse: %#v", resp)
	}
	call := contents[len(contents)-2].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionCall"].(map[string]any)
	args := call["args"].(map[string]any)
	if args["input"] == "" {
		t.Fatalf("custom input not preserved: %#v", call)
	}
}
