package main

import (
	"testing"

	"dsc/core"
)

// TestProjectPathsForLegacyAndProject legacy 布局下默认项目复用数据根目录（不迁移），
// 其余项目使用 projects/<id>/ 独立目录。
func TestProjectPathsForLegacyAndProject(t *testing.T) {
	dataDir := t.TempDir()
	rec := projectRecord{ID: "id-a"}

	legacy := projectPathsFor(dataDir, rec, true)
	if legacy.Sessions != core.PJoin(dataDir, "sessions") || legacy.Memory != core.PJoin(dataDir, core.MemoryDirName) {
		t.Fatalf("legacy 布局应复用根目录: %+v", legacy)
	}
	normal := projectPathsFor(dataDir, rec, false)
	if normal.Sessions != core.PJoin(dataDir, "projects", "id-a", "sessions") {
		t.Fatalf("普通项目应使用 projects/<id>/: %+v", normal)
	}
	other := projectPathsFor(dataDir, projectRecord{ID: "id-b"}, false)
	if other.Sessions == normal.Sessions || other.Memory == normal.Memory {
		t.Fatal("不同项目目录不应相同")
	}
}
