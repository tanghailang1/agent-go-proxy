package main

import (
	"testing"
	"unicode/utf8"
)

func TestParseCatPoolImportRow(t *testing.T) {
	cases := []struct {
		input, phone, slot string
	}{
		{"01117602278 设备-38A，【无法支付Timeout】", "01117602278", "38A"},
		{"01109437175 设备-40A,代收代付成功9.8", "01109437175", "40A"},
		{"01152973071 设备-59A, 【无法支付Timeout】， 【疑似代付受限】", "01152973071", "59A"},
		{"01117602278,38A", "01117602278", "38A"},
		{"4.01 +201154128943", "+201154128943", "4.01"},
		{"5.01 +201119120957", "+201119120957", "5.01"},
		{"+201154128943 4.01", "+201154128943", "4.01"},
		{"4.01, +201154128943", "+201154128943", "4.01"},
		{"4.01\t+201154128943", "+201154128943", "4.01"},
		{"04A +201154128943", "+201154128943", "04A"},
		{"+201154128943 04A", "+201154128943", "04A"},
		{"4.01 201154128943", "201154128943", "4.01"},
		{"4.01 01154128943", "01154128943", "4.01"},
	}
	for _, testCase := range cases {
		phone, slot, ok := parseCatPoolImportRow(testCase.input)
		if !ok || phone != testCase.phone || slot != testCase.slot {
			t.Errorf("parseCatPoolImportRow(%q) = %q, %q, %v (want %q, %q, true)", testCase.input, phone, slot, ok, testCase.phone, testCase.slot)
		}
	}
}

func TestTruncateRuneSafety(t *testing.T) {
	text := "无法向该号码发送短信已切换为 WhatsApp。请检查您的 WhatsApp 消息并输入收到的代码。如果收不到，请点击重新发送。"
	for i := 1; i <= len(text)+5; i++ {
		truncated := truncate(text, i)
		if !utf8.ValidString(truncated) {
			t.Fatalf("truncate(text, %d) 产生了非法的 UTF-8 序列: %q", i, truncated)
		}
	}
}

func TestCatPoolOpenAIExtraction(t *testing.T) {
	content := "您的 OpenAI 验证代码是：199562"
	code := gptPhoneCodeRE.FindString(content)
	if code != "199562" {
		t.Fatalf("gptPhoneCodeRE.FindString(%q) = %q, want 199562", content, code)
	}
}

func TestNormalizeCatPoolStoredSlot(t *testing.T) {
	cases := []struct {
		input    string
		expected string
	}{
		{"DEVICE01A", "01A"},
		{"DEVICE02A", "02A"},
		{"DEVICE03A", "03A"},
		{"DEVICE05A", "05A"},
		{"device-06A", "06A"},
		{"Device_07A", "07A"},
		{"设备08A", "08A"},
		{"设备-10A", "10A"},
		{"DEVICE12A", "12A"},
		{"PORT13A", "13A"},
		{"端口-15A", "15A"},
		{"1A", "01A"},
		{"01A", "01A"},
		{"1.01", "01A"},
		{"2.02", "02B"},
		{"4.01", "04A"},
		{"5.01", "05A"},
	}
	for _, tc := range cases {
		got := normalizeCatPoolStoredSlot(tc.input)
		if got != tc.expected {
			t.Errorf("normalizeCatPoolStoredSlot(%q) = %q, want %q", tc.input, got, tc.expected)
		}
	}
}

func TestNormalizeCatPoolSlotMatching(t *testing.T) {
	slotA := normalizeCatPoolSlot("DEVICE01A")
	slotB := normalizeCatPoolSlot("01A")
	slotC := normalizeCatPoolSlot("1A")
	if slotA != "1.01" || slotB != "1.01" || slotC != "1.01" {
		t.Fatalf("normalizeCatPoolSlot failed: A=%q, B=%q, C=%q", slotA, slotB, slotC)
	}
	if normalizeCatPoolSlot("04A") != "4.01" {
		t.Fatalf("normalizeCatPoolSlot(04A) want 4.01, got %q", normalizeCatPoolSlot("04A"))
	}
	if normalizeCatPoolSlot("4.01") != "4.01" {
		t.Fatalf("normalizeCatPoolSlot(4.01) want 4.01, got %q", normalizeCatPoolSlot("4.01"))
	}
}

func TestNormalizeCatPoolPhone(t *testing.T) {
	// 指定国家：埃及
	p1, c1, err := normalizeCatPoolPhone("+201154128943", "埃及")
	if err != nil || p1 != "+201154128943" || c1 != "埃及" {
		t.Fatalf("normalizeCatPoolPhone(+201154128943, 埃及) = %q, %q, %v", p1, c1, err)
	}
	// 不指定国家：自动根据 +20 推导埃及
	p2, c2, err := normalizeCatPoolPhone("+201154128943", "")
	if err != nil || p2 != "+201154128943" || c2 != "埃及" {
		t.Fatalf("normalizeCatPoolPhone(+201154128943, '') = %q, %q, %v", p2, c2, err)
	}
	// 没带 + 但带了 20 且指定埃及
	p3, c3, err := normalizeCatPoolPhone("201154128943", "埃及")
	if err != nil || p3 != "+201154128943" || c3 != "埃及" {
		t.Fatalf("normalizeCatPoolPhone(201154128943, 埃及) = %q, %q, %v", p3, c3, err)
	}
	// 本地号码指定埃及
	p4, c4, err := normalizeCatPoolPhone("01154128943", "埃及")
	if err != nil || p4 != "+201154128943" || c4 != "埃及" {
		t.Fatalf("normalizeCatPoolPhone(01154128943, 埃及) = %q, %q, %v", p4, c4, err)
	}
}
