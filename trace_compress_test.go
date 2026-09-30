package main

import (
	"strings"
	"testing"
)

func TestTraceCompressDecompress(t *testing.T) {
	// 1. 测试空输入
	comp, err := compressTraceString("")
	if err != nil || comp != nil {
		t.Fatalf("expected nil for empty string, got comp=%v, err=%v", comp, err)
	}
	if decompressTraceBlob(nil) != "" {
		t.Fatalf("expected empty string for nil blob")
	}

	// 2. 测试未压缩的历史数据直接还原（平滑兼容性）
	rawLegacy := `{"role":"user","content":"hello world"}`
	legacyResult := decompressTraceBlob([]byte(rawLegacy))
	if legacyResult != rawLegacy {
		t.Fatalf("legacy string mismatch: got %q, want %q", legacyResult, rawLegacy)
	}

	// 3. 测试大文本压缩与还原
	largeText := strings.Repeat("Agent proxy request body content for testing compression ratio. ", 500)
	compressed, err := compressTraceString(largeText)
	if err != nil {
		t.Fatalf("compress failed: %v", err)
	}
	if len(compressed) >= len(largeText) {
		t.Fatalf("expected compression to reduce size: %d >= %d", len(compressed), len(largeText))
	}
	t.Logf("Original size: %d bytes, Compressed size: %d bytes (Ratio: %.2f%%)",
		len(largeText), len(compressed), float64(len(compressed))/float64(len(largeText))*100)

	decompressed := decompressTraceBlob(compressed)
	if decompressed != largeText {
		t.Fatalf("decompressed mismatch!")
	}

	// 4. 测试防二次压缩（幂等性）
	doubleCompressed, err := compressTraceBlob(compressed)
	if err != nil {
		t.Fatalf("re-compress failed: %v", err)
	}
	if len(doubleCompressed) != len(compressed) {
		t.Fatalf("re-compress altered already compressed data")
	}
}
