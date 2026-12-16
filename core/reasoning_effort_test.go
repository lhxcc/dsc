package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeReasoningEffort(t *testing.T) {
	cases := map[string]string{
		"":        "",
		"  ":      "",
		"high":    "high",
		" HIGH ":  "high",
		"Minimal": "minimal",
		"none":    "none",
		"max":     "max",
	}
	for in, want := range cases {
		got, err := NormalizeReasoningEffort(in)
		if err != nil || got != want {
			t.Fatalf("NormalizeReasoningEffort(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := NormalizeReasoningEffort("xhigh"); err == nil {
		t.Fatal("xhigh 不在统一六档内，应报错")
	}
}

// activeKeyCount 统计未被注释的有效 DSC_REASONING_EFFORT 键行数。
func activeKeyCount(content string) int {
	n := 0
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "DSC_REASONING_EFFORT:") {
			n++
		}
	}
	return n
}

func TestPersistReasoningEffortRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	const src = `# 顶部注释保留
default_llm: llm-anthropic
plugins:
  - name: llm-anthropic
    type: llm
    enabled: true
    env:
      DSC_ANTHROPIC_MODEL: "Agentic-Turbo-Coder"
      # 推理强度说明注释
      #DSC_REASONING_EFFORT: "high"
  - name: tool-filesystem
    type: tool
    enabled: true
`
	if err := os.WriteFile(path, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	m := &Manager{}
	m.SetConfigPath(path)

	read := func() string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	// 新增
	if err := m.persistReasoningEffort("llm-anthropic", "high"); err != nil {
		t.Fatalf("persist add: %v", err)
	}
	got := read()
	if !strings.Contains(got, "DSC_REASONING_EFFORT: high") {
		t.Fatalf("未写入 DSC_REASONING_EFFORT:\n%s", got)
	}
	if !strings.Contains(got, "# 顶部注释保留") || !strings.Contains(got, "# 推理强度说明注释") {
		t.Fatalf("注释丢失:\n%s", got)
	}
	if !strings.Contains(got, "name: tool-filesystem") || strings.Contains(got, "tool-filesystem\n    env") {
		t.Fatalf("其它条目被破坏:\n%s", got)
	}

	// 修改
	if err := m.persistReasoningEffort("llm-anthropic", "low"); err != nil {
		t.Fatalf("persist update: %v", err)
	}
	got = read()
	if activeKeyCount(got) != 1 || !strings.Contains(got, "\n              DSC_REASONING_EFFORT: low") &&
		!strings.Contains(got, "\n      DSC_REASONING_EFFORT: low") {
		t.Fatalf("修改后应只有一条 low:\n%s", got)
	}

	// 删除（恢复默认）
	if err := m.persistReasoningEffort("llm-anthropic", ""); err != nil {
		t.Fatalf("persist remove: %v", err)
	}
	got = read()
	if activeKeyCount(got) != 0 {
		t.Fatalf("删除后仍存在键:\n%s", got)
	}
	if !strings.Contains(got, "# 推理强度说明注释") {
		t.Fatalf("删除后注释丢失:\n%s", got)
	}
	// 解析仍应得到原始配置结构
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if cfg.DefaultLLM != "llm-anthropic" || len(cfg.Plugins) != 2 || cfg.Plugins[0].Name != "llm-anthropic" {
		t.Fatalf("配置结构异常: %+v", cfg)
	}
	if _, exists := cfg.Plugins[0].Env["DSC_REASONING_EFFORT"]; exists {
		t.Fatalf("env 仍含键: %+v", cfg.Plugins[0].Env)
	}
}
