package main

import (
	"encoding/json"
	"testing"
)

func TestRouteTestRequestBody(t *testing.T) {
	tests := []struct {
		name     string
		protocol string
		wantKey  string
	}{
		{name: "chat completions", protocol: "chat_completions", wantKey: "messages"},
		{name: "responses", protocol: "responses", wantKey: "input"},
		{name: "anthropic messages", protocol: "messages", wantKey: "messages"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, err := routeTestRequestBody(APIRoute{Model: "test-model", Protocol: tt.protocol})
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			if got["model"] != "test-model" || got[tt.wantKey] == nil {
				t.Fatalf("unexpected request body: %#v", got)
			}
		})
	}
}

func TestRouteTestRequestBodyRequiresModel(t *testing.T) {
	if _, err := routeTestRequestBody(APIRoute{Protocol: "chat_completions"}); err == nil {
		t.Fatal("expected missing model error")
	}
}
