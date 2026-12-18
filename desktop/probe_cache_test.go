package main

import (
	"os"
	"testing"
	"time"

	"dsc/core"
)

// TestProbeCacheHitSkipsProbe 缓存命中时不再探测；key 忽略尾部斜杆与空白。
func TestProbeCacheHitSkipsProbe(t *testing.T) {
	calls := 0
	c := newProbeCache(t.TempDir())
	c.probe = func(string) int { calls++; return 1234 }

	if w, src := c.resolve("http://x:1/", 0); w != 1234 || src != "probe" || calls != 1 {
		t.Fatalf("首次应同步探测: w=%d src=%s calls=%d", w, src, calls)
	}
	if w, src := c.resolve(" http://x:1 ", 0); w != 1234 || src != "cache" || calls != 1 {
		t.Fatalf("再次应命中缓存且不探测: w=%d src=%s calls=%d", w, src, calls)
	}
}

// TestProbeCacheStaleUsesOldThenRefreshes 过期条目：本次用旧值，后台刷新后更新。
func TestProbeCacheStaleUsesOldThenRefreshes(t *testing.T) {
	now := time.Now().Unix()
	c := newProbeCache(t.TempDir())
	c.entries[normalizeProbeKey("http://x:1")] = probeCacheEntry{
		Window:    4096,
		UpdatedAt: now - int64(probeCacheTTL/time.Second) - 10,
	}
	c.now = func() int64 { return now }
	refreshed := make(chan struct{})
	c.probe = func(string) int {
		close(refreshed)
		return 8192
	}

	if w, src := c.resolve("http://x:1", 0); w != 4096 || src != "cache-stale" {
		t.Fatalf("过期条目应先用旧值: w=%d src=%s", w, src)
	}
	select {
	case <-refreshed:
	case <-time.After(2 * time.Second):
		t.Fatal("后台刷新未触发")
	}
	// 等刷新结果落内存（probe 返回后才会 store）。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if w, src := c.resolve("http://x:1", 0); w == 8192 && src == "cache" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("后台刷新后应命中 8192")
}

// TestProbeCacheCorruptFile 缓存文件损坏时按空缓存处理，不阻塞启动。
func TestProbeCacheCorruptFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(core.PJoin(dir, probeCacheFileName), []byte("{not json"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c := newProbeCache(dir)
	c.probe = func(string) int { return 2048 }
	if w, src := c.resolve("http://x:1", 0); w != 2048 || src != "probe" {
		t.Fatalf("损坏缓存应回退探测: w=%d src=%s", w, src)
	}
}

// TestProbeCachePersists 缓存跨实例（重启）生效：新实例不再探测。
func TestProbeCachePersists(t *testing.T) {
	dir := t.TempDir()
	c1 := newProbeCache(dir)
	c1.probe = func(string) int { return 3072 }
	if w, _ := c1.resolve("http://x:1", 0); w != 3072 {
		t.Fatalf("首次探测: %d", w)
	}

	c2 := newProbeCache(dir)
	c2.probe = func(string) int { t.Fatal("重启后应命中缓存，不应再探测"); return 0 }
	if w, src := c2.resolve("http://x:1", 0); w != 3072 || src != "cache" {
		t.Fatalf("跨实例缓存失效: w=%d src=%s", w, src)
	}
}

// TestProbeCacheClampsConfigured configured 大于探测值时应钳制，来源带 -clamped。
func TestProbeCacheClampsConfigured(t *testing.T) {
	c := newProbeCache(t.TempDir())
	c.probe = func(string) int { return 4096 }
	if w, src := c.resolve("http://x:1", 100000); w != 4096 || src != "probe-clamped" {
		t.Fatalf("应钳制到探测值: w=%d src=%s", w, src)
	}
	if w, src := c.resolve("http://x:1", 100000); w != 4096 || src != "cache-clamped" {
		t.Fatalf("缓存也应钳制: w=%d src=%s", w, src)
	}
}
