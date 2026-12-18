package core

import (
	"os"
	"testing"

	"dsc/session"
)

// TestManagerConfigPathOverrides 验证桌面端把用户数据挪出 ExecDir 所需的四个
// 目录覆盖生效：会话/导出/定时任务/presets 都落在指定位置，而不是 ExecDir 下。
func TestManagerConfigPathOverrides(t *testing.T) {
	execDir := t.TempDir()
	sessionDir := PJoin(t.TempDir(), "proj-a", "sessions")
	cronDir := PJoin(t.TempDir(), "proj-a", "cron")
	presetsDir := PJoin(t.TempDir(), "config", "presets")
	exportDir := PJoin(t.TempDir(), "exports")

	m := NewManager(&ManagerConfig{
		ExecDir:    execDir,
		SessionDir: sessionDir,
		CronDir:    cronDir,
		PresetsDir: presetsDir,
		ExportDir:  exportDir,
	})
	t.Cleanup(m.Shutdown)

	if got := m.SessionDir(); got != sessionDir {
		t.Fatalf("SessionDir 覆盖失效: got %q want %q", got, sessionDir)
	}
	if _, err := m.sessionStore(); err != nil {
		t.Fatalf("sessionStore: %v", err)
	}
	if fi, err := os.Stat(sessionDir); err != nil || !fi.IsDir() {
		t.Fatalf("会话目录应创建在覆盖路径 %s: %v", sessionDir, err)
	}

	if got := m.exportDir(); got != exportDir {
		t.Fatalf("ExportDir 覆盖失效: got %q want %q", got, exportDir)
	}

	if err := os.MkdirAll(presetsDir, 0o755); err != nil {
		t.Fatalf("mkdir presets: %v", err)
	}
	if err := os.WriteFile(PJoin(presetsDir, "thin.yaml"), []byte("persona: test\n"), 0o644); err != nil {
		t.Fatalf("write preset: %v", err)
	}
	found := false
	for _, name := range m.ListModes() {
		if name == "thin" {
			found = true
		}
	}
	if !found {
		t.Fatalf("ListModes 应读取覆盖后的 presets 目录，got %v", m.ListModes())
	}

	if err := m.StartCron(); err != nil {
		t.Fatalf("StartCron: %v", err)
	}
	m.StopCron()
	if fi, err := os.Stat(cronDir); err != nil || !fi.IsDir() {
		t.Fatalf("cron 目录应创建在覆盖路径 %s: %v", cronDir, err)
	}
}

// TestManagerConfigPathDefaults 覆盖字段为空时保持原有路径（TUI 行为不变）。
func TestManagerConfigPathDefaults(t *testing.T) {
	execDir := t.TempDir()
	m := NewManager(&ManagerConfig{ExecDir: execDir})

	if got, want := m.sessionDir(), session.Dir(execDir); got != want {
		t.Fatalf("默认会话目录: got %q want %q", got, want)
	}
	if got, want := m.cronDir(), PJoin(execDir, "cron"); got != want {
		t.Fatalf("默认 cron 目录: got %q want %q", got, want)
	}
	if got, want := m.presetsDir(), PJoin(execDir, "config", "presets"); got != want {
		t.Fatalf("默认 presets 目录: got %q want %q", got, want)
	}
	if got, want := m.exportDir(), PJoin(execDir, "exports"); got != want {
		t.Fatalf("默认导出目录: got %q want %q", got, want)
	}
}
