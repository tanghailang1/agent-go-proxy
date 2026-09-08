package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCleanupOldLogs(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "log_cleanup_test_*")
	if err != nil {
		t.Fatalf("create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	today := time.Now().Format("2006-01-02")
	yesterday := time.Now().AddDate(0, 0, -1).Format("2006-01-02")
	threeDaysAgo := time.Now().AddDate(0, 0, -3).Format("2006-01-02")

	// 创建今天的文件
	todayFile := filepath.Join(tempDir, today+"-test-model.log")
	if err := os.WriteFile(todayFile, []byte("today"), 0644); err != nil {
		t.Fatalf("write today file: %v", err)
	}

	// 创建昨天的文件
	yesterdayFile := filepath.Join(tempDir, yesterday+"-test-model.log")
	if err := os.WriteFile(yesterdayFile, []byte("yesterday"), 0644); err != nil {
		t.Fatalf("write yesterday file: %v", err)
	}

	// 创建前天的目录
	oldDir := filepath.Join(tempDir, threeDaysAgo)
	if err := os.MkdirAll(oldDir, 0755); err != nil {
		t.Fatalf("write old dir: %v", err)
	}

	// 执行清理
	cleanupOldLogs(tempDir)

	// 验证今天的文件保留
	if _, err := os.Stat(todayFile); os.IsNotExist(err) {
		t.Errorf("today's log file should be preserved")
	}

	// 验证昨天和前天的被删除
	if _, err := os.Stat(yesterdayFile); !os.IsNotExist(err) {
		t.Errorf("yesterday's log file should be deleted")
	}
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Errorf("old directory should be deleted")
	}
}
