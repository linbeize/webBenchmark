package main

import (
	"context"
	"testing"
	"time"
)

func TestParseSize(t *testing.T) {
	cases := []struct {
		in      string
		want    int64
		wantErr bool
	}{
		{"", 0, false},
		{"0", 0, false},
		{"1024", 1024, false},
		{"1k", 1 << 10, false},
		{"1KB", 1 << 10, false},
		{"1kib", 1 << 10, false},
		{"1m", 1 << 20, false},
		{"10MB", 10 << 20, false},
		{"1.5g", 1<<30 + 1<<29, false},
		{"2G", 2 << 30, false},
		{"1t", 1 << 40, false},
		{"10MB/s", 10 << 20, false},
		{"10mbps", 10 << 20, false},
		{"  500m  ", 500 << 20, false},
		{"-5", 0, true},
		{"abc", 0, true},
		{"10xb", 0, true},
		{"m", 0, true},
	}
	for _, c := range cases {
		got, err := parseSize(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("parseSize(%q): expected error, got %d", c.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseSize(%q): unexpected error %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("parseSize(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

// TestRateLimit 验证共享令牌桶确实把聚合速率压到设定值附近。
func TestRateLimit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	c := &limitControl{}
	const rate = 1 << 20 // 1 MB/s
	c.init(ctx, cancel, rate, 0)

	// 桶初始就有一秒突发额度，先把它放掉，再测稳态速率。
	c.waitRate(rate, nil)

	start := time.Now()
	const chunk = 64 << 10
	const total = 2 << 20 // 想再放 2MB，稳态下至少要 ~2s
	for sent := 0; sent < total; sent += chunk {
		c.waitRate(chunk, nil)
	}
	elapsed := time.Since(start).Seconds()
	if elapsed < 1.5 {
		t.Errorf("rate limiter too loose: pushed %d bytes in %.2fs (cap %d B/s)", total, elapsed, rate)
	}
}

func TestMaxBytesTrips(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	c := &limitControl{}
	c.init(ctx, cancel, 0, 1000)
	c.onBytes(500, 500, nil)
	if ctx.Err() != nil {
		t.Fatal("tripped before reaching the cap")
	}
	c.onBytes(1000, 500, nil)
	if ctx.Err() == nil {
		t.Fatal("did not trip at the cap")
	}
}

func TestSetMaxBytesImmediateTrip(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	old := stats.bytes.Load()
	defer stats.bytes.Store(old)
	stats.bytes.Store(2000)

	c := &limitControl{}
	c.init(ctx, cancel, 0, 0)
	c.SetMaxBytes(1000) // already past it -> stop now
	if ctx.Err() == nil {
		t.Fatal("lowering the cap below current usage should stop the run")
	}
}
