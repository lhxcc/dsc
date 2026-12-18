package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"dsc/core"
)

// newTestHost 构造一个只接线了注册表/目录字段的 Host（不启动 GUI、不拉插件）。
func newTestHost(t *testing.T, projects []projectRecord, activeID string) (*Host, string) {
	t.Helper()
	dataDir := t.TempDir()
	reg := newProjectRegistry()
	reg.Projects = projects
	reg.ActiveID = activeID
	h := NewHost()
	h.dataDir = dataDir
	h.execDir = t.TempDir()
	h.registry = reg
	return h, dataDir
}

// TestOpenProjectRejectsBusyAndMissing 忙时与目录失效都必须被前置守卫拒绝。
func TestOpenProjectRejectsBusyAndMissing(t *testing.T) {
	okDir := t.TempDir()
	canonOK, err := canonicalProjectDir(okDir)
	if err != nil {
		t.Fatalf("canonical: %v", err)
	}
	missing := core.PJoin(t.TempDir(), "gone")
	h, _ := newTestHost(t, []projectRecord{
		{ID: "a", Path: canonOK, Name: "A"},
		{ID: "b", Path: missing, Name: "B"},
	}, "a")

	h.busy = true
	if _, err := h.OpenProject("b"); err == nil || !strings.Contains(err.Error(), "回合") {
		t.Fatalf("忙时应拒绝切换: %v", err)
	}

	h.busy = false
	if _, err := h.OpenProject("b"); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("目录失效时应拒绝并提示重定位: %v", err)
	}
	if _, err := h.OpenProject("missing-id"); err == nil {
		t.Fatal("不存在的项目应报错")
	}
}

// TestCreateProjectDedupes 同一目录重复加入返回同一条记录，不新增。
func TestCreateProjectDedupes(t *testing.T) {
	dir := t.TempDir()
	h, dataDir := newTestHost(t, nil, "")
	first, err := h.CreateProject(dir)
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	second, err := h.CreateProject(core.PJoin(dir, "."))
	if err != nil {
		t.Fatalf("CreateProject again: %v", err)
	}
	if first.ID != second.ID {
		t.Fatalf("同一目录应去重: %s vs %s", first.ID, second.ID)
	}
	reg, err := loadRegistry(dataDir)
	if err != nil {
		t.Fatalf("loadRegistry: %v", err)
	}
	if len(reg.Projects) != 1 {
		t.Fatalf("注册表应只有一条: %+v", reg.Projects)
	}
}

// TestRemoveProjectRules 当前可用项目不可移除；其它项目可移除，deleteData 才删目录。
func TestRemoveProjectRules(t *testing.T) {
	activeDir := t.TempDir()
	otherDir := t.TempDir()
	canonActive, _ := canonicalProjectDir(activeDir)
	canonOther, _ := canonicalProjectDir(otherDir)
	h, dataDir := newTestHost(t, []projectRecord{
		{ID: "a", Path: canonActive, Name: "A"},
		{ID: "b", Path: canonOther, Name: "B"},
	}, "a")

	if err := h.RemoveProject("a", false); err == nil {
		t.Fatal("不可移除当前项目")
	}
	if err := h.RemoveProject("b", true); err != nil {
		t.Fatalf("RemoveProject: %v", err)
	}
	if _, err := os.Stat(core.PJoin(dataDir, "projects", "b")); !os.IsNotExist(err) {
		t.Fatalf("deleteData=true 应删除项目数据目录: %v", err)
	}
	reg, _ := loadRegistry(dataDir)
	if len(reg.Projects) != 1 || reg.Projects[0].ID != "a" {
		t.Fatalf("注册表应只剩当前项目: %+v", reg.Projects)
	}
}

// TestRenameAndPin 重命名校验与置顶持久化。
func TestRenameAndPin(t *testing.T) {
	dir := t.TempDir()
	canon, _ := canonicalProjectDir(dir)
	h, dataDir := newTestHost(t, []projectRecord{{ID: "a", Path: canon, Name: "A"}}, "a")

	if err := h.RenameProject("a", "   "); err == nil {
		t.Fatal("空名应被拒绝")
	}
	if err := h.RenameProject("a", "新名字"); err != nil {
		t.Fatalf("RenameProject: %v", err)
	}
	if err := h.SetProjectPinned("a", true); err != nil {
		t.Fatalf("SetProjectPinned: %v", err)
	}
	reg, _ := loadRegistry(dataDir)
	if reg.Projects[0].Name != "新名字" || !reg.Projects[0].Pinned {
		t.Fatalf("改名/置顶未持久化: %+v", reg.Projects[0])
	}
}

// TestRememberSession 会话选择写回项目记录。
func TestRememberSession(t *testing.T) {
	dir := t.TempDir()
	canon, _ := canonicalProjectDir(dir)
	h, dataDir := newTestHost(t, []projectRecord{{ID: "a", Path: canon, Name: "A"}}, "a")
	h.projectID = "a"

	h.rememberSession("sess-42")
	reg, _ := loadRegistry(dataDir)
	if reg.Projects[0].LastSession != "sess-42" {
		t.Fatalf("LastSession 未写回: %+v", reg.Projects[0])
	}

	// 排序辅助：置顶项目排在最前（Projects API 的排序口径）。
	reg.Projects = append(reg.Projects, projectRecord{ID: "b", Path: canon, Name: "B", Pinned: true, LastOpenedAt: time.Now().Unix()})
	_ = saveRegistry(dataDir, reg)
	h.registry = reg
	list := h.Projects()
	if len(list) != 2 || list[0].ID != "b" {
		t.Fatalf("Projects 应按置顶优先排序: %+v", list)
	}
}
