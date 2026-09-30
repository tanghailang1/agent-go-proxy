package main

import (
	"bytes"
	"compress/gzip"
	"io"
)

// isGzipBytes 判断字节切片是否是 gzip 格式（标准魔数 0x1f, 0x8b）
func isGzipBytes(b []byte) bool {
	return len(b) >= 2 && b[0] == 0x1f && b[1] == 0x8b
}

// compressTraceBlob 压缩字节切片（文本或 JSON）为 gzip 二进制。
// 如果为空，返回 nil；如果已经是 gzip 格式，原样返回防重复压缩。
func compressTraceBlob(raw []byte) ([]byte, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if isGzipBytes(raw) {
		return raw, nil
	}
	var buf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := gw.Write(raw); err != nil {
		_ = gw.Close()
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// compressTraceString 压缩字符串为 gzip 二进制切片
func compressTraceString(s string) ([]byte, error) {
	if s == "" {
		return nil, nil
	}
	return compressTraceBlob([]byte(s))
}

// decompressTraceBlob 将可能经过 gzip 压缩的二进制切片解压为 UTF-8 字符串。
// 若未压缩（如历史旧数据），则直接返回原始字符串，做到无缝向下兼容。
func decompressTraceBlob(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if !isGzipBytes(b) {
		return string(b)
	}
	gr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return string(b)
	}
	defer gr.Close()
	out, err := io.ReadAll(gr)
	if err != nil {
		return string(b)
	}
	return string(out)
}
