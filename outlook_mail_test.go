package main

import "testing"

func TestExtractVerificationCode(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{
			name: "xai confirmation code with hyphen",
			text: "SpaceXAI confirmation code: 032-288\nValidate your email",
			want: "032288",
		},
		{
			name: "microsoft security code",
			text: "Security code: 190871",
			want: "190871",
		},
		{
			name: "chatgpt chinese code",
			text: "你的临时 ChatGPT 登录代码为 801745",
			want: "801745",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := extractVerificationCode(tt.text); got != tt.want {
				t.Fatalf("extractVerificationCode() = %q, want %q", got, tt.want)
			}
		})
	}
}
