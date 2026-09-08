package main

import (
	"context"
	"testing"
	"time"
)

func TestTraceCleanupDateCalculation(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.Local)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	yesterdayStart := todayStart.AddDate(0, 0, -1)

	// 昨天零点应该是 2026-09-07 00:00:00
	expectedYesterdayStart := time.Date(2026, 9, 7, 0, 0, 0, 0, time.Local)
	if !yesterdayStart.Equal(expectedYesterdayStart) {
		t.Fatalf("expected yesterdayStart to be %v, got %v", expectedYesterdayStart, yesterdayStart)
	}

	// 2026-09-06 23:59:59 应该被清理 (< yesterdayStart)
	dayBeforeYesterday := time.Date(2026, 9, 6, 23, 59, 59, 0, time.Local)
	if !dayBeforeYesterday.Before(yesterdayStart) {
		t.Errorf("dayBeforeYesterday should be before yesterdayStart")
	}

	// 2026-09-07 00:00:00 应该保留 (not before yesterdayStart)
	yesterdayExact := time.Date(2026, 9, 7, 0, 0, 0, 0, time.Local)
	if yesterdayExact.Before(yesterdayStart) {
		t.Errorf("yesterday exact start should NOT be before yesterdayStart")
	}

	// 2026-09-08 09:00:00 应该保留 (not before yesterdayStart)
	todayTime := time.Date(2026, 9, 8, 9, 0, 0, 0, time.Local)
	if todayTime.Before(yesterdayStart) {
		t.Errorf("todayTime should NOT be before yesterdayStart")
	}
}

func TestCheckAndCleanupTracesIfNeededWithDB(t *testing.T) {
	dsn := "root:123456@tcp(127.0.0.1:3306)/agent_go_proxy?parseTime=true&charset=utf8mb4&loc=Asia%2FShanghai"
	store, err := NewStore(dsn)
	if err != nil {
		t.Skipf("cannot connect to mysql test db: %v", err)
	}
	defer store.Close()

	ctx := context.Background()

	// 第一次调用：应该执行（如果是当天第一次）或跳过（若已执行）
	handled, err := store.CheckAndCleanupTracesIfNeeded(ctx)
	if err != nil {
		t.Fatalf("first check error: %v", err)
	}

	// 第二次立即调用：必然跳过（handled == false）
	handledSecond, err := store.CheckAndCleanupTracesIfNeeded(ctx)
	if err != nil {
		t.Fatalf("second check error: %v", err)
	}
	if handledSecond {
		t.Fatalf("expected second check to be skipped, but handled was true")
	}

	// 验证 setting 中保存的是今天的日期
	todayStr := time.Now().Format("2006-01-02")
	val, err := store.GetSetting(ctx, SettingLastTraceCleanupDate, "")
	if err != nil {
		t.Fatalf("get setting error: %v", err)
	}
	if val != todayStr {
		t.Fatalf("expected last cleanup date to be %s, got %s", todayStr, val)
	}
	_ = handled
}
