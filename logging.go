package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type logEntry struct {
	Timestamp    string              `json:"timestamp"`
	Phase        string              `json:"phase,omitempty"`
	DurationMS   int64               `json:"duration_ms"`
	Method       string              `json:"method"`
	Path         string              `json:"path"`
	UpstreamURL  string              `json:"upstream_url"`
	Model        string              `json:"model,omitempty"`
	Status       int                 `json:"status"`
	RequestBody  string              `json:"request_body"`
	ResponseBody string              `json:"response_body"`
	RequestHdrs  map[string][]string `json:"request_headers,omitempty"`
	ResponseHdrs map[string][]string `json:"response_headers,omitempty"`
	AdapterInfo  map[string]any      `json:"adapter_info,omitempty"`
	Error        string              `json:"error,omitempty"`
}

type logWriter struct {
	dir string
	ch  chan logEntry
	wg  sync.WaitGroup
}

func newLogWriter(dir string) *logWriter {
	cleanupOldLogs(dir)
	lw := &logWriter{
		dir: dir,
		ch:  make(chan logEntry, 1024),
	}
	lw.wg.Add(1)
	go lw.loop()
	return lw
}

// cleanupOldLogs 清理 logDir 中当天以前的历史日志文件和目录
func cleanupOldLogs(dir string) {
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	now := time.Now()
	todayPrefix := now.Format("2006-01-02")
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())

	for _, entry := range entries {
		name := entry.Name()
		if name == "." || name == ".." || name == ".DS_Store" || name == ".gitignore" {
			continue
		}

		isOld := false
		// 规则 1：以 YYYY-MM-DD 开头的文件或目录，判断日期是否早于今天
		if len(name) >= 10 && name[4] == '-' && name[7] == '-' {
			datePart := name[:10]
			if datePart < todayPrefix {
				isOld = true
			}
		}

		// 规则 2：按最后修改时间判断是否早于当天零点
		if !isOld {
			if info, err := entry.Info(); err == nil {
				if info.ModTime().Before(todayStart) {
					isOld = true
				}
			}
		}

		if isOld {
			target := filepath.Join(dir, name)
			if err := os.RemoveAll(target); err != nil {
				log.Printf("clean old log %s: %v", target, err)
			} else {
				log.Printf("cleaned old log: %s", target)
			}
		}
	}
}


func (lw *logWriter) Write(entry logEntry) {
	select {
	case lw.ch <- entry:
	default:
		log.Printf("log queue full; dropping entry for %s %s", entry.Method, entry.Path)
	}
}

func (lw *logWriter) Close() {
	close(lw.ch)
	lw.wg.Wait()
}

func (lw *logWriter) loop() {
	defer lw.wg.Done()
	for entry := range lw.ch {
		if err := lw.append(entry); err != nil {
			log.Printf("write log: %v", err)
		}
	}
}

func (lw *logWriter) append(entry logEntry) error {
	if err := os.MkdirAll(lw.dir, 0755); err != nil {
		return err
	}
	name := time.Now().Format("2006-01-02") + "-" + sanitizeModelForFile(entry.Model) + ".log"
	path := filepath.Join(lw.dir, name)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer file.Close()

	encoded, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	if _, err := file.Write(append(encoded, '\n')); err != nil {
		return err
	}
	return nil
}

// sanitizeModelForFile 把模型名清洗成安全的文件名片段:模型名常含 '/'、':' 等
// (如 nvidia/nemotron...:free、claude-sonnet-4),这些在文件名里非法或有歧义,
// 一律替换成 '_'。空模型归为 unknown。
func sanitizeModelForFile(model string) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return "unknown"
	}
	var b strings.Builder
	for _, r := range model {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := b.String()
	if len(out) > 80 {
		out = out[:80]
	}
	return out
}

func sanitizeHeader(src http.Header) map[string][]string {
	out := make(map[string][]string, len(src))
	for key, values := range src {
		copied := make([]string, len(values))
		copy(copied, values)
		out[key] = copied
	}
	return out
}
