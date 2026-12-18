package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"dsc/boot"
	"dsc/core"
)

// 上下文窗口探测结果缓存：按 base_url 记住上次探测到的窗口值。
//
// 动机：切换项目会重建宿主，而原流程每次都同步探测窗口——端点不可达时（内网地址、
// 服务未启动）要走完重试，本机实测可等 90 秒，切换体验不可接受。
// 策略：命中且新鲜直接用；超过 24h 先用旧值并后台刷新；从未探测过才同步探测一次。
// 缓存只用于窗口选择，不参与沙箱/预算等强约束。
const (
	probeCacheFileName = "probe-cache.json"
	probeCacheVersion  = 1
	probeCacheTTL      = 24 * time.Hour
)

type probeCacheEntry struct {
	Window    int   `json:"window"`
	UpdatedAt int64 `json:"updatedAt"`
}

type probeCacheDocument struct {
	Version int                        `json:"version"`
	Entries map[string]probeCacheEntry `json:"entries"`
}

type probeCache struct {
	path string

	mu       sync.Mutex
	entries  map[string]probeCacheEntry
	refresh  map[string]bool // 单飞标记：同一 base_url 同时只跑一个后台刷新
	probe    func(baseURL string) int
	now      func() int64
	persist  func(doc probeCacheDocument) error
	lastErr  error
}

// newProbeCache 打开（或初始化）<dataDir>/probe-cache.json。文件损坏时按空缓存处理。
func newProbeCache(dataDir string) *probeCache {
	c := &probeCache{
		path:    core.PJoin(dataDir, probeCacheFileName),
		entries: map[string]probeCacheEntry{},
		refresh: map[string]bool{},
		probe: func(baseURL string) int {
			w, _ := boot.ProbeContextWindowWithRetry(baseURL)
			return w
		},
		now: func() int64 { return time.Now().Unix() },
	}
	c.persist = func(doc probeCacheDocument) error { return writeProbeCacheFile(c.path, doc) }
	if data, err := os.ReadFile(c.path); err == nil {
		var doc probeCacheDocument
		if json.Unmarshal(data, &doc) == nil && doc.Entries != nil {
			c.entries = doc.Entries
		}
	}
	return c
}

func normalizeProbeKey(baseURL string) string {
	return strings.TrimRight(strings.TrimSpace(baseURL), "/")
}

// resolve 解析当前应使用的上下文窗口。返回窗口与来源（config/probe/cache/cache-stale…）。
func (c *probeCache) resolve(baseURL string, configured int) (int, string) {
	key := normalizeProbeKey(baseURL)
	if key == "" {
		window, source, _ := boot.ResolveContextWindow(configured, 0, boot.DefaultContextWindow)
		return window, source
	}

	c.mu.Lock()
	entry, ok := c.entries[key]
	c.mu.Unlock()

	if ok {
		age := c.now() - entry.UpdatedAt
		if age < int64(probeCacheTTL/time.Second) {
			return c.apply(configured, entry.Window, "cache")
		}
		c.refreshAsync(key, baseURL)
		return c.apply(configured, entry.Window, "cache-stale")
	}

	window := c.probe(baseURL)
	if window > 0 {
		c.store(key, window)
	}
	return c.apply(configured, window, "probe")
}

// apply 复用 boot 的口径（configured 优先、probed 上限钳制），仅改写来源标签。
func (c *probeCache) apply(configured, probed int, source string) (int, string) {
	window, resolved, _ := boot.ResolveContextWindow(configured, probed, boot.DefaultContextWindow)
	switch resolved {
	case "probe":
		return window, source
	case "probe-clamped":
		return window, source + "-clamped"
	default:
		return window, resolved
	}
}

// store 写入内存缓存并落盘（落盘失败只记录，不影响本次窗口选择）。
func (c *probeCache) store(key string, window int) {
	c.mu.Lock()
	c.entries[key] = probeCacheEntry{Window: window, UpdatedAt: c.now()}
	c.mu.Unlock()
	c.save()
}

// refreshAsync 后台刷新一个过期条目；同一 key 单飞。
func (c *probeCache) refreshAsync(key, baseURL string) {
	c.mu.Lock()
	if c.refresh[key] {
		c.mu.Unlock()
		return
	}
	c.refresh[key] = true
	c.mu.Unlock()

	go func() {
		defer func() {
			c.mu.Lock()
			delete(c.refresh, key)
			c.mu.Unlock()
		}()
		if window := c.probe(baseURL); window > 0 {
			c.store(key, window)
		}
	}()
}

func (c *probeCache) save() {
	c.mu.Lock()
	doc := probeCacheDocument{Version: probeCacheVersion, Entries: map[string]probeCacheEntry{}}
	for k, v := range c.entries {
		doc.Entries[k] = v
	}
	c.mu.Unlock()
	if err := c.persist(doc); err != nil {
		c.mu.Lock()
		c.lastErr = err
		c.mu.Unlock()
	}
}

// writeProbeCacheFile 原子写缓存文件（tmp → sync → rename）。
func writeProbeCacheFile(path string, doc probeCacheDocument) error {
	if err := os.MkdirAll(core.PDir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("提交探测缓存: %w", err)
	}
	return nil
}
