package main

import (
	"os"
	"testing"
	"time"

	"dsc/core"
)

// TestProjectRegistryRoundTrip 字段保真：写入后读回，逐字段（含 Version/ActiveID/
// LastSession）一致——注册表是唯一状态源，任何字段丢掉都会表现为“重启后丢项目”。
func TestProjectRegistryRoundTrip(t *testing.T) {
	dataDir := t.TempDir()
	now := time.Now().Unix()
	reg := newProjectRegistry()
	reg.ActiveID = "id-a"
	reg.Projects = []projectRecord{
		{ID: "id-a", Path: "/tmp/a", Name: "A", Pinned: true, CreatedAt: now, LastOpenedAt: now, LastSession: "sess-1"},
		{ID: "id-b", Path: "/tmp/b", Name: "B", CreatedAt: now - 10, LastOpenedAt: now - 5},
	}
	if err := saveRegistry(dataDir, reg); err != nil {
		t.Fatalf("saveRegistry: %v", err)
	}
	got, err := loadRegistry(dataDir)
	if err != nil {
		t.Fatalf("loadRegistry: %v", err)
	}
	if got.Version != reg.Version || got.ActiveID != reg.ActiveID || len(got.Projects) != 2 {
		t.Fatalf("顶层字段丢失: %+v", got)
	}
	for i := range reg.Projects {
		if got.Projects[i] != reg.Projects[i] {
			t.Fatalf("记录字段丢失: got %+v want %+v", got.Projects[i], reg.Projects[i])
		}
	}
}

// TestLoadRegistryFallsBackToBackup 主文件损坏时用 .bak 恢复。
func TestLoadRegistryFallsBackToBackup(t *testing.T) {
	dataDir := t.TempDir()
	first := newProjectRegistry()
	first.Projects = []projectRecord{{ID: "id-a", Path: "/tmp/a", Name: "A"}}
	if err := saveRegistry(dataDir, first); err != nil {
		t.Fatalf("save first: %v", err)
	}
	second := newProjectRegistry()
	second.Projects = append(first.Projects, projectRecord{ID: "id-b", Path: "/tmp/b", Name: "B"})
	if err := saveRegistry(dataDir, second); err != nil {
		t.Fatalf("save second: %v", err)
	}
	// 破坏主文件，保留 .bak（保存 second 时写入的是 first 的有效内容）。
	if err := os.WriteFile(core.PJoin(dataDir, projectsFileName), []byte("not json"), 0o644); err != nil {
		t.Fatalf("corrupt: %v", err)
	}
	got, err := loadRegistry(dataDir)
	if err != nil {
		t.Fatalf("loadRegistry: %v", err)
	}
	if len(got.Projects) != 1 || got.Projects[0].ID != "id-a" {
		t.Fatalf("应从 .bak 恢复旧版注册表，got %+v", got.Projects)
	}
}

// TestCanonicalProjectDirAndID 符号链接与拼写差异归一到同一 ID；非目录报错。
func TestCanonicalProjectDirAndID(t *testing.T) {
	realDir := t.TempDir()
	link := core.PJoin(t.TempDir(), "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("当前平台不支持 symlink: %v", err)
	}
	canonReal, err := canonicalProjectDir(realDir)
	if err != nil {
		t.Fatalf("canonical real: %v", err)
	}
	canonLink, err := canonicalProjectDir(link)
	if err != nil {
		t.Fatalf("canonical link: %v", err)
	}
	if canonLink != canonReal {
		t.Fatalf("符号链接应归一到真实路径: %q vs %q", canonLink, canonReal)
	}
	if projectID(canonLink) != projectID(canonReal) {
		t.Fatal("同一目录的不同写法应得到同一 ID")
	}
	if _, err := canonicalProjectDir(core.PJoin(realDir, "missing")); err == nil {
		t.Fatal("不存在的目录应报错")
	}
	file := core.PJoin(realDir, "f.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if _, err := canonicalProjectDir(file); err == nil {
		t.Fatal("文件路径应报错（项目必须是目录）")
	}
}

// TestSortProjects 置顶 → 最近打开 → 名称（忽略大小写）。
func TestSortProjects(t *testing.T) {
	list := []projectRecord{
		{ID: "1", Name: "beta", LastOpenedAt: 100},
		{ID: "2", Name: "alpha", LastOpenedAt: 200},
		{ID: "3", Name: "Pinned", LastOpenedAt: 1, Pinned: true},
	}
	sortProjects(list)
	if list[0].ID != "3" || list[1].ID != "2" || list[2].ID != "1" {
		t.Fatalf("排序错误: %+v", list)
	}
}

// TestSelectActiveProject ActiveID 失效时按排序取第一个可用项目；全失效报错。
func TestSelectActiveProject(t *testing.T) {
	okDir := t.TempDir()
	ok, err := canonicalProjectDir(okDir)
	if err != nil {
		t.Fatalf("canonical: %v", err)
	}
	missing := core.PJoin(t.TempDir(), "gone")
	reg := newProjectRegistry()
	reg.ActiveID = "missing-id"
	reg.Projects = []projectRecord{
		{ID: "missing-id", Path: missing, Name: "gone", Pinned: true},
		{ID: "ok-id", Path: ok, Name: "ok"},
	}
	rec, err := selectActiveProject(reg)
	if err != nil {
		t.Fatalf("selectActiveProject: %v", err)
	}
	if rec == nil || rec.ID != "ok-id" || reg.ActiveID != "ok-id" {
		t.Fatalf("应回落到可用项目并回写 ActiveID: rec=%+v active=%q", rec, reg.ActiveID)
	}

	reg2 := newProjectRegistry()
	reg2.Projects = []projectRecord{{ID: "x", Path: missing, Name: "gone"}}
	if _, err := selectActiveProject(reg2); err == nil {
		t.Fatal("全部不可用时应返回错误")
	}
}

// TestRelocateProjectRecord 重定位保留 ID/LastSession；路径冲突与不存在都拒绝。
func TestRelocateProjectRecord(t *testing.T) {
	from := t.TempDir()
	to := t.TempDir()
	canonFrom, _ := canonicalProjectDir(from)
	canonTo, _ := canonicalProjectDir(to)
	reg := newProjectRegistry()
	reg.Projects = []projectRecord{
		{ID: "id-a", Path: canonFrom, Name: "A", LastSession: "sess-1"},
		{ID: "id-b", Path: canonTo, Name: "B"},
	}
	rec, err := relocateProjectRecord(reg, "id-a", core.PJoin(from, "."))
	if err != nil {
		t.Fatalf("relocate: %v", err)
	}
	if rec.ID != "id-a" || rec.LastSession != "sess-1" {
		t.Fatalf("重定位应保留 ID 与会话: %+v", rec)
	}
	other := t.TempDir()
	if _, err := relocateProjectRecord(reg, "id-a", other); err != nil {
		t.Fatalf("relocate to new dir: %v", err)
	}
	if _, err := relocateProjectRecord(reg, "id-a", canonTo); err == nil {
		t.Fatal("目标已被其它项目占用时应拒绝")
	}
	if _, err := relocateProjectRecord(reg, "missing", other); err == nil {
		t.Fatal("不存在的项目应报错")
	}
}

// TestProjectDirs 每个项目的状态目录互相独立，且都在 <dataDir>/projects/<id>/ 下。
func TestProjectDirs(t *testing.T) {
	dataDir := t.TempDir()
	a := projectDirs(dataDir, projectRecord{ID: "id-a"})
	b := projectDirs(dataDir, projectRecord{ID: "id-b"})
	if a.Sessions == b.Sessions || a.Memory == b.Memory || a.Temp == b.Temp {
		t.Fatal("不同项目的目录不应相同")
	}
	base := core.PJoin(dataDir, "projects", "id-a")
	if a.Root != base || a.Sessions != core.PJoin(base, "sessions") {
		t.Fatalf("目录布局错误: %+v", a)
	}
}

// TestSanitizeProjectSessions 注册表里以 ".usage" 结尾的 lastSessionId 是历史版本
// 误把用量账本当会话记下的，读到即清理；合法 id 原样保留。
func TestSanitizeProjectSessions(t *testing.T) {
	reg := &projectRegistry{
		ActiveID: "id-a",
		Projects: []projectRecord{
			{ID: "id-a", LastSession: "Users--apple--workspace--golang--dsc-E33D238F.usage"},
			{ID: "id-b", LastSession: "Users--apple--workspace--golang--dsc-E33D238F"},
			{ID: "id-c"},
		},
	}
	if !sanitizeProjectSessions(reg) {
		t.Fatal("应报告发生了清理")
	}
	if reg.Projects[0].LastSession != "" {
		t.Fatalf("账本 id 应被清理, got %q", reg.Projects[0].LastSession)
	}
	if reg.Projects[1].LastSession != "Users--apple--workspace--golang--dsc-E33D238F" {
		t.Fatalf("合法 id 不应改动, got %q", reg.Projects[1].LastSession)
	}
	if sanitizeProjectSessions(reg) {
		t.Fatal("已清理过时不应再报告改动")
	}
}
