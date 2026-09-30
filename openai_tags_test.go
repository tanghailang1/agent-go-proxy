package main

import "testing"

func TestMergeOpenAIAccountTags(t *testing.T) {
	if got, want := mergeOpenAIAccountTags("free,登录失败", "登录失败，需人工处理"), "free,登录失败,需人工处理"; got != want {
		t.Fatalf("mergeOpenAIAccountTags() = %q, want %q", got, want)
	}

	// 已经标记为封了的账号，再追加「登录失败」时，不应加入
	if got, want := mergeOpenAIAccountTags("封了", "登录失败"), "封了"; got != want {
		t.Fatalf("mergeOpenAIAccountTags() = %q, want %q", got, want)
	}
	if got, want := mergeOpenAIAccountTags("Codex封禁", "登录失败"), "Codex封禁"; got != want {
		t.Fatalf("mergeOpenAIAccountTags() = %q, want %q", got, want)
	}

	// 已经标记为封了且历史带有「登录失败」的账号，再次刷新时应自动剔除「登录失败」
	if got, want := mergeOpenAIAccountTags("封了,登录失败", "登录失败"), "封了"; got != want {
		t.Fatalf("mergeOpenAIAccountTags() = %q, want %q", got, want)
	}
	if got, want := mergeOpenAIAccountTags("封了,需人工,登录失败", "登录失败"), "封了,需人工"; got != want {
		t.Fatalf("mergeOpenAIAccountTags() = %q, want %q", got, want)
	}

	// 已经标记为封了的账号，追加其他非登录失败标签时，其他标签正常合并
	if got, want := mergeOpenAIAccountTags("封了", "需换绑,登录失败"), "封了,需换绑"; got != want {
		t.Fatalf("mergeOpenAIAccountTags() = %q, want %q", got, want)
	}
}
