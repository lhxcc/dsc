package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"

	"dsc/core"
	"dsc/session"
)

// 项目注册表文件（<dataDir>/projects.json）。ID 是 canonical path 派生的不透明主键：
// 创建后即使重定位（改 Path）也保持不变，<dataDir>/projects/<id>/ 下的会话因此不丢。
const (
	projectsFileName = "projects.json"
	projectsBackup   = "projects.json.bak"
	projectsVersion  = 1
)

// sanitizeProjectSessions 清理注册表里非法的 LastSession（如历史版本把用量账本
// "<id>.usage" 记成了会话）。返回是否发生了改动，调用方据此决定是否落盘。
func sanitizeProjectSessions(reg *projectRegistry) bool {
	if reg == nil {
		return false
	}
	changed := false
	for i := range reg.Projects {
		last := strings.TrimSpace(reg.Projects[i].LastSession)
		if last == "" {
			continue
		}
		if !session.ValidID(last) {
			reg.Projects[i].LastSession = ""
			changed = true
		}
	}
	return changed
}

// projectRecord 是一个项目的持久化记录。
type projectRecord struct {
	ID           string `json:"id"`
	Path         string `json:"path"` // canonical 绝对路径（正斜杆）
	Name         string `json:"name"`
	Pinned       bool   `json:"pinned"`
	CreatedAt    int64  `json:"createdAt"`
	LastOpenedAt int64  `json:"lastOpenedAt"`
	LastSession  string `json:"lastSessionId,omitempty"`
}

// projectRegistry 是项目清单的持久化结构。
type projectRegistry struct {
	Version  int             `json:"version"`
	ActiveID string          `json:"activeId"`
	Projects []projectRecord `json:"projects"`
}

// projectPaths 是某个项目的全部状态目录（统一在这里拼，避免多处散落）。
type projectPaths struct {
	Root        string
	Sessions    string
	Memory      string
	Attachments string
	Temp        string
	Cron        string
}

func newProjectRegistry() *projectRegistry {
	return &projectRegistry{Version: projectsVersion}
}

// projectDto 把持久化记录投影为页面 DTO（Available 实时判定，不落盘）。
func projectDto(rec projectRecord, activeID string) ProjectDto {
	return ProjectDto{
		ID:           rec.ID,
		Path:         rec.Path,
		Name:         rec.Name,
		Pinned:       rec.Pinned,
		LastOpenedAt: rec.LastOpenedAt,
		Current:      rec.ID == activeID,
		Available:    projectDirAvailable(rec),
	}
}

// projectDirs 返回项目的数据目录集合。
func projectDirs(dataDir string, rec projectRecord) projectPaths {
	base := core.PJoin(dataDir, "projects", rec.ID)
	return projectPaths{
		Root:        base,
		Sessions:    core.PJoin(base, "sessions"),
		Memory:      core.PJoin(base, "memory"),
		Attachments: core.PJoin(base, "attachments"),
		Temp:        core.PJoin(base, "temp"),
		Cron:        core.PJoin(base, "cron"),
	}
}

// canonicalProjectDir 规范化项目目录：去空白、反斜杆转正斜杆、绝对化、解析符号链接，
// 并要求目标存在且是目录。目录名/大小写差异通过 projectKey 归一后去重。
func canonicalProjectDir(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", errors.New("项目路径不能为空")
	}
	p = strings.ReplaceAll(p, `\\`, "/")
	p = strings.ReplaceAll(p, "\\", "/")
	abs, err := core.PAbs(p)
	if err != nil {
		return "", fmt.Errorf("项目路径绝对化失败: %w", err)
	}
	abs = core.PClean(abs)
	if real, lerr := core.PEvalSymlinks(abs); lerr == nil {
		abs = core.PClean(real)
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("项目目录不可用: %w", err)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("项目路径不是目录: %s", abs)
	}
	return abs, nil
}

// projectKey 是去重键：macOS/Windows 文件系统大小写不敏感，统一小写。
func projectKey(path string) string {
	p := core.PClean(path)
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

// projectID 由 canonical path 派生（前 12 位 hex），仅用于目录键与引用。
func projectID(path string) string {
	sum := sha256.Sum256([]byte(projectKey(path)))
	return hex.EncodeToString(sum[:])[:12]
}

// baseName 返回路径的最后一段（用于项目默认名）。
func baseName(path string) string {
	_, name := core.PSplit(core.PClean(path))
	return name
}

func newProjectRecord(canonicalPath string, now int64) projectRecord {
	return projectRecord{
		ID:           projectID(canonicalPath),
		Path:         canonicalPath,
		Name:         baseName(canonicalPath),
		CreatedAt:    now,
		LastOpenedAt: now,
	}
}

// sortProjects 是唯一排序点：置顶 → 最近打开 → 名称（忽略大小写）。
func sortProjects(list []projectRecord) {
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Pinned != list[j].Pinned {
			return list[i].Pinned
		}
		if list[i].LastOpenedAt != list[j].LastOpenedAt {
			return list[i].LastOpenedAt > list[j].LastOpenedAt
		}
		return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name)
	})
}

func findProject(reg *projectRegistry, id string) *projectRecord {
	if reg == nil {
		return nil
	}
	for i := range reg.Projects {
		if reg.Projects[i].ID == id {
			return &reg.Projects[i]
		}
	}
	return nil
}

func findProjectByPath(reg *projectRegistry, path string) *projectRecord {
	if reg == nil {
		return nil
	}
	key := projectKey(path)
	for i := range reg.Projects {
		if projectKey(reg.Projects[i].Path) == key {
			return &reg.Projects[i]
		}
	}
	return nil
}

// projectDirAvailable 判断项目路径当前是否仍可用（用于失效标记与启动选择）。
func projectDirAvailable(rec projectRecord) bool {
	fi, err := os.Stat(rec.Path)
	return err == nil && fi.IsDir()
}

// ensureDefaultProject 注册表为空时用 fallbackRoot 建默认项目并设为 active。
// 返回新增记录与是否新建；注册表非空时返回 (nil,false,nil)。
func ensureDefaultProject(reg *projectRegistry, fallbackRoot string, now int64) (*projectRecord, bool, error) {
	if reg == nil {
		return nil, false, errors.New("注册表为空")
	}
	if len(reg.Projects) > 0 {
		return nil, false, nil
	}
	root, err := canonicalProjectDir(fallbackRoot)
	if err != nil {
		return nil, false, err
	}
	reg.Projects = append(reg.Projects, newProjectRecord(root, now))
	rec := &reg.Projects[len(reg.Projects)-1]
	reg.ActiveID = rec.ID
	return rec, true, nil
}

// selectActiveProject 选出启动时的活动项目：ActiveID 可用则用之；否则按排序取第一个
// 可用项目并回写 ActiveID；全部不可用返回错误（调用方进入可操作错误态）。
func selectActiveProject(reg *projectRegistry) (*projectRecord, error) {
	if reg == nil || len(reg.Projects) == 0 {
		return nil, errors.New("没有可用项目")
	}
	if rec := findProject(reg, reg.ActiveID); rec != nil && projectDirAvailable(*rec) {
		return rec, nil
	}
	sorted := append([]projectRecord(nil), reg.Projects...)
	sortProjects(sorted)
	for i := range sorted {
		if !projectDirAvailable(sorted[i]) {
			continue
		}
		reg.ActiveID = sorted[i].ID
		return findProject(reg, sorted[i].ID), nil
	}
	return nil, errors.New("项目目录均不可用，请重新打开或重新定位项目")
}

// relocateProjectRecord 把项目重新定位到 newPath：保留 ID/Name/LastSession，
// 新路径已被其它项目占用则拒绝。
func relocateProjectRecord(reg *projectRegistry, id, newPath string) (*projectRecord, error) {
	rec := findProject(reg, id)
	if rec == nil {
		return nil, fmt.Errorf("项目 %s 不存在", id)
	}
	canon, err := canonicalProjectDir(newPath)
	if err != nil {
		return nil, err
	}
	if other := findProjectByPath(reg, canon); other != nil && other.ID != id {
		return nil, fmt.Errorf("该目录已被项目 %q 使用", other.Name)
	}
	rec.Path = canon
	return rec, nil
}

// readRegistryFile 读取并校验一个注册表文件。
func readRegistryFile(path string) (*projectRegistry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var reg projectRegistry
	if err := json.Unmarshal(data, &reg); err != nil {
		return nil, fmt.Errorf("解析 %s: %w", path, err)
	}
	if reg.Version == 0 {
		reg.Version = projectsVersion
	}
	if reg.Projects == nil {
		reg.Projects = []projectRecord{}
	}
	return &reg, nil
}

// loadRegistry 读取注册表；主文件损坏时回退 .bak；两者都不存在时返回空注册表。
func loadRegistry(dataDir string) (*projectRegistry, error) {
	primary := core.PJoin(dataDir, projectsFileName)
	reg, err := readRegistryFile(primary)
	if err == nil {
		return reg, nil
	}
	if bak, bakErr := readRegistryFile(core.PJoin(dataDir, projectsBackup)); bakErr == nil {
		return bak, nil
	}
	if os.IsNotExist(err) {
		return newProjectRegistry(), nil
	}
	return newProjectRegistry(), err
}

// saveRegistry 原子写注册表：先把旧的有效文件复制为 .bak，再写 tmp → sync → rename。
func saveRegistry(dataDir string, reg *projectRegistry) error {
	if reg.Version == 0 {
		reg.Version = projectsVersion
	}
	if reg.Projects == nil {
		reg.Projects = []projectRecord{}
	}
	primary := core.PJoin(dataDir, projectsFileName)
	if old, err := os.ReadFile(primary); err == nil {
		var probe projectRegistry
		if json.Unmarshal(old, &probe) == nil {
			_ = os.WriteFile(core.PJoin(dataDir, projectsBackup), old, 0o644)
		}
	}
	data, err := json.MarshalIndent(reg, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化项目注册表: %w", err)
	}
	tmp := primary + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("写项目注册表: %w", err)
	}
	if _, werr := f.Write(data); werr != nil {
		f.Close()
		return fmt.Errorf("写项目注册表: %w", werr)
	}
	if serr := f.Sync(); serr != nil {
		f.Close()
		return fmt.Errorf("同步项目注册表: %w", serr)
	}
	if cerr := f.Close(); cerr != nil {
		return fmt.Errorf("关闭项目注册表: %w", cerr)
	}
	if err := os.Rename(tmp, primary); err != nil {
		return fmt.Errorf("提交项目注册表: %w", err)
	}
	return nil
}
