package main

import (
	"os"
	"runtime"
	"testing"

	"dsc/core"
)

// writeRuntime 在 dir 下造一个最小可用的 DSC 运行目录（plugins/ + config 模板）。
func writeRuntime(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(core.PJoin(dir, "plugins"), 0o755); err != nil {
		t.Fatalf("mkdir plugins: %v", err)
	}
	cfgDir := core.PJoin(dir, "config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	if err := os.WriteFile(core.PJoin(cfgDir, "config.example.yaml"), []byte("default_llm: llm-anthropic\n"), 0o644); err != nil {
		t.Fatalf("write config.example.yaml: %v", err)
	}
}

// TestResolveHomeDirFromMacOSBundle 回归 macOS 安装包现场：可执行文件在
// Contents/MacOS、内置运行时在 Contents/Resources/dsc-runtime，二者不同级；
// 只按「可执行文件旁」找会漏掉随包运行时，启动直接报「内置 DSC 运行目录不可用」。
func TestResolveHomeDirFromMacOSBundle(t *testing.T) {
	appDir := core.PJoin(t.TempDir(), "DSC-Desktop.app")
	exeDir := core.PJoin(appDir, "Contents", "MacOS")
	if err := os.MkdirAll(exeDir, 0o755); err != nil {
		t.Fatalf("mkdir exeDir: %v", err)
	}
	runtimeDir := core.PJoin(appDir, "Contents", "Resources", "dsc-runtime")
	writeRuntime(t, runtimeDir)

	got := resolveHomeDirFrom(exeDir, core.PJoin(t.TempDir(), "elsewhere"))
	if got != core.PClean(runtimeDir) {
		t.Fatalf("应选中 .app 包内运行时 %s，实际 %s", runtimeDir, got)
	}
}

// TestResolveHomeDirFromLegacyLayout 旧布局：可执行文件直接放在运行目录里。
func TestResolveHomeDirFromLegacyLayout(t *testing.T) {
	exeDir := t.TempDir()
	writeRuntime(t, exeDir)

	got := resolveHomeDirFrom(exeDir, core.PJoin(t.TempDir(), "elsewhere"))
	if got != core.PClean(exeDir) {
		t.Fatalf("旧布局应回落到可执行文件目录 %s，实际 %s", exeDir, got)
	}
}

// TestResolveHomeDirFromMissing 内置运行时缺失时回退可执行文件目录，
// 由 boot 报「内置 DSC 运行目录不可用」而不是静默挑到无关目录。
func TestResolveHomeDirFromMissing(t *testing.T) {
	exeDir := core.PJoin(t.TempDir(), "bin")
	if err := os.MkdirAll(exeDir, 0o755); err != nil {
		t.Fatalf("mkdir exeDir: %v", err)
	}

	got := resolveHomeDirFrom(exeDir, core.PJoin(t.TempDir(), "elsewhere"))
	if got != core.PClean(exeDir) {
		t.Fatalf("无可用运行目录时应回退可执行文件目录 %s，实际 %s", exeDir, got)
	}
}

// TestProjectRootOrHome 校验默认项目根：普通路径原样返回；文件系统根（访达启动时
// 的 cwd）回退用户主目录，避免生成一个根目录项目、把沙箱边界放到整个磁盘。
func TestProjectRootOrHome(t *testing.T) {
	dir := t.TempDir()
	if got := projectRootOrHome(dir); got != core.PClean(dir) {
		t.Fatalf("普通目录不应改写, got %s", got)
	}
	root := "/"
	if runtime.GOOS == "windows" {
		root = "C:/"
	}
	got := projectRootOrHome(root)
	if core.PDir(got) == got {
		t.Fatalf("文件系统根应回退到非根目录, got %s", got)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("无法定位用户主目录")
	}
	if got != core.PClean(home) {
		t.Fatalf("应回退用户主目录 %s, got %s", home, got)
	}
}

// TestEffectiveHistoryInjection 校验切换项目按「继续会话」处理：
// 负值（不注入恢复历史）失效、0 与 N>0 原样保留；冷启动不改配置语义。
func TestEffectiveHistoryInjection(t *testing.T) {
	cases := []struct {
		configured   int
		continuation bool
		want         int
	}{
		{-1, false, -1},
		{-1, true, 0},
		{0, true, 0},
		{0, false, 0},
		{50, true, 50},
		{50, false, 50},
	}
	for _, c := range cases {
		if got := effectiveHistoryInjection(c.configured, c.continuation); got != c.want {
			t.Fatalf("effectiveHistoryInjection(%d,%v)=%d want %d", c.configured, c.continuation, got, c.want)
		}
	}
}
