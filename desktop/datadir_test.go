package main

import (
	"os"
	"testing"
	"time"

	"dsc/core"
)

// writeFile 在 path 建文件（自动建父目录）。
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(core.PDir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func mustExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("应存在 %s: %v", path, err)
	}
}

// TestResolveDataDirExplicit DSC_DATA_DIR 显式覆盖生效，且与 runtimeDir 不同视为跨根。
func TestResolveDataDirExplicit(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DSC_DATA_DIR", dir)
	t.Setenv("DSC_HOME", "")

	got, legacy, err := resolveDataDir(t.TempDir())
	if err != nil {
		t.Fatalf("resolveDataDir: %v", err)
	}
	if got != core.PClean(dir) {
		t.Fatalf("应使用 DSC_DATA_DIR: got %q want %q", got, core.PClean(dir))
	}
	if legacy {
		t.Fatal("跨根场景不应标记为 legacy 布局")
	}
}

// TestResolveDataDirLegacyHome 只设 DSC_HOME 时沿用该目录并进入 legacy（不迁移）。
func TestResolveDataDirLegacyHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("DSC_DATA_DIR", "")
	t.Setenv("DSC_HOME", home)

	got, legacy, err := resolveDataDir(t.TempDir())
	if err != nil {
		t.Fatalf("resolveDataDir: %v", err)
	}
	if got != core.PClean(home) {
		t.Fatalf("应沿用 DSC_HOME: got %q want %q", got, core.PClean(home))
	}
	if !legacy {
		t.Fatal("DSC_HOME 场景应标记为 legacy 布局")
	}
}

// TestMigrateLegacyDataIdempotent 覆盖跨根迁移：数据落到默认项目目录、
// 标记写入；第二次迁移不改动已落位文件。
func TestMigrateLegacyDataIdempotent(t *testing.T) {
	runtimeDir := t.TempDir()
	dataDir := t.TempDir()
	writeFile(t, core.PJoin(runtimeDir, "config", "config.yaml"), "old: 1\n")
	writeFile(t, core.PJoin(runtimeDir, "sessions", "sess-1.jsonl"), "{}\n")
	writeFile(t, core.PJoin(runtimeDir, core.MemoryDirName, "m.txt"), "memory\n")
	writeFile(t, core.PJoin(runtimeDir, "attachments", "a.png"), "png\n")
	writeFile(t, core.PJoin(runtimeDir, "cron", "cron.json"), "{}\n")

	if err := migrateLegacyData(runtimeDir, dataDir, "proj1"); err != nil {
		t.Fatalf("migrateLegacyData: %v", err)
	}
	cfg := core.PJoin(dataDir, "config", "config.yaml")
	sess := core.PJoin(dataDir, "projects", "proj1", "sessions", "sess-1.jsonl")
	mustExist(t, cfg)
	mustExist(t, sess)
	mustExist(t, core.PJoin(dataDir, "projects", "proj1", "memory", "m.txt"))
	mustExist(t, core.PJoin(dataDir, "projects", "proj1", "attachments", "a.png"))
	mustExist(t, core.PJoin(dataDir, "projects", "proj1", "cron", "cron.json"))
	if !migrated(dataDir) {
		t.Fatal("迁移完成后应写入标记")
	}

	before, err := os.Stat(sess)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	time.Sleep(10 * time.Millisecond)
	if err := migrateLegacyData(runtimeDir, dataDir, "proj1"); err != nil {
		t.Fatalf("第二次 migrateLegacyData: %v", err)
	}
	after, err := os.Stat(sess)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatalf("幂等迁移不应改写已落位文件: before=%v after=%v", before.ModTime(), after.ModTime())
	}
}

// TestMigrateKeepsExistingFiles 迁移不覆盖目标已有文件：首次启动生成的 config.yaml
// 与用户改过的 presets 以先到者为准，但缺失的 sessions 仍会补迁。
func TestMigrateKeepsExistingFiles(t *testing.T) {
	runtimeDir := t.TempDir()
	dataDir := t.TempDir()
	writeFile(t, core.PJoin(runtimeDir, "config", "config.yaml"), "from-bundle: true\n")
	writeFile(t, core.PJoin(runtimeDir, "sessions", "sess-1.jsonl"), "{}\n")
	existing := core.PJoin(dataDir, "config", "config.yaml")
	writeFile(t, existing, "user-edited: true\n")

	if err := migrateLegacyData(runtimeDir, dataDir, "proj1"); err != nil {
		t.Fatalf("migrateLegacyData: %v", err)
	}
	data, err := os.ReadFile(existing)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != "user-edited: true\n" {
		t.Fatalf("目标已有文件不应被覆盖: %q", string(data))
	}
	mustExist(t, core.PJoin(dataDir, "projects", "proj1", "sessions", "sess-1.jsonl"))
}

// TestMigrateSkipsLegacyLayout 同根（legacy 布局）不迁移、不写标记。
func TestMigrateSkipsLegacyLayout(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, core.PJoin(dir, "sessions", "s.jsonl"), "{}\n")

	if err := migrateLegacyData(dir, dir, "proj1"); err != nil {
		t.Fatalf("migrateLegacyData: %v", err)
	}
	if migrated(dir) {
		t.Fatal("legacy 布局不应写迁移标记")
	}
	if _, err := os.Stat(core.PJoin(dir, "projects")); !os.IsNotExist(err) {
		t.Fatal("legacy 布局不应创建 projects 目录")
	}
}

// TestMigrateFailsOnUnwritableTarget 目标不可写时返回错误，且不留下迁移标记。
func TestMigrateFailsOnUnwritableTarget(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root 不受目录权限限制")
	}
	runtimeDir := t.TempDir()
	dataDir := t.TempDir()
	writeFile(t, core.PJoin(runtimeDir, "sessions", "s.jsonl"), "{}\n")
	if err := os.Chmod(dataDir, 0o500); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dataDir, 0o755) })

	if err := migrateLegacyData(runtimeDir, dataDir, "proj1"); err == nil {
		t.Fatal("目标不可写时应返回错误")
	}
	if migrated(dataDir) {
		t.Fatal("失败迁移不应写入标记")
	}
}
