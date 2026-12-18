package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"dsc/core"
	"dsc/jobs"
	"dsc/session"

	"github.com/egoist/mygo"
)

// 本文件是桌面端「项目」能力对页面暴露的 API：列表、创建、切换、重命名、置顶、
// 移除与失效重定位。所有注册表读写都在 regMu 下；切换本身由 switchMu 串行化，
// 两者分开是为了切项目期间仍能响应状态查询（State/Projects 只读 regMu）。

const maxProjectNameLen = 80

// projectsSnapshot 返回按「置顶 → 最近打开 → 名称」排序的 DTO 与 ActiveID。
func (h *Host) projectsSnapshot() ([]ProjectDto, string) {
	h.mu.Lock()
	reg := h.registry
	h.mu.Unlock()
	if reg == nil {
		return nil, ""
	}
	h.regMu.Lock()
	defer h.regMu.Unlock()
	list := append([]projectRecord(nil), reg.Projects...)
	active := reg.ActiveID
	sortProjects(list)
	out := make([]ProjectDto, 0, len(list))
	for _, p := range list {
		out = append(out, projectDto(p, active))
	}
	return out, active
}

// Projects 返回项目列表（已排序）。
func (h *Host) Projects() []ProjectDto {
	list, _ := h.projectsSnapshot()
	return list
}

// PickProjectFolder 打开系统目录选择框，返回所选目录；取消时返回空串。
func (h *Host) PickProjectFolder() (string, error) {
	h.mu.Lock()
	w := h.win
	h.mu.Unlock()
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent:            w,
		Title:             "选择项目文件夹",
		ButtonLabel:       "打开",
		Directory:         true,
		CreateDirectories: true,
	})
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", nil
	}
	return paths[0], nil
}

// CreateProject 把一个目录加入项目列表（已存在则返回原记录），不切换。
func (h *Host) CreateProject(path string) (ProjectDto, error) {
	canon, err := canonicalProjectDir(path)
	if err != nil {
		return ProjectDto{}, err
	}
	h.regMu.Lock()
	defer h.regMu.Unlock()
	reg, dataDir := h.registryState()
	if reg == nil || dataDir == "" {
		return ProjectDto{}, errors.New("宿主尚未就绪")
	}
	if existing := findProjectByPath(reg, canon); existing != nil {
		return projectDto(*existing, reg.ActiveID), nil
	}
	rec := newProjectRecord(canon, time.Now().Unix())
	reg.Projects = append(reg.Projects, rec)
	if err := saveRegistry(dataDir, reg); err != nil {
		reg.Projects = reg.Projects[:len(reg.Projects)-1]
		return ProjectDto{}, err
	}
	return projectDto(rec, reg.ActiveID), nil
}

// OpenProject 切换到指定项目（重建宿主运行时）；忙时与后台任务运行时拒绝。
func (h *Host) OpenProject(id string) (ProjectDto, error) {
	return h.openProject(id, false)
}

// RelocateProject 为失效项目重新选择目录：保留 ID 与会话；若它是当前项目则重新拉起。
func (h *Host) RelocateProject(id string) (ProjectDto, error) {
	path, err := h.PickProjectFolder()
	if err != nil {
		return ProjectDto{}, err
	}
	if strings.TrimSpace(path) == "" {
		return ProjectDto{}, nil // 用户取消
	}
	h.regMu.Lock()
	reg, dataDir := h.registryState()
	if reg == nil || dataDir == "" {
		h.regMu.Unlock()
		return ProjectDto{}, errors.New("宿主尚未就绪")
	}
	rec, rerr := relocateProjectRecord(reg, id, path)
	if rerr != nil {
		h.regMu.Unlock()
		return ProjectDto{}, rerr
	}
	rec.LastOpenedAt = time.Now().Unix()
	isActive := reg.ActiveID == id
	dto := projectDto(*rec, reg.ActiveID)
	if serr := saveRegistry(dataDir, reg); serr != nil {
		h.regMu.Unlock()
		return ProjectDto{}, serr
	}
	h.regMu.Unlock()

	if isActive {
		if _, oerr := h.openProject(id, true); oerr != nil {
			return dto, oerr
		}
	}
	return dto, nil
}

// RenameProject 修改项目显示名（不改路径）。
func (h *Host) RenameProject(id, name string) error {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > maxProjectNameLen || strings.ContainsAny(name, "\r\n") {
		return fmt.Errorf("项目名需为 1-%d 个字符且不能包含换行", maxProjectNameLen)
	}
	h.regMu.Lock()
	defer h.regMu.Unlock()
	reg, dataDir := h.registryState()
	if reg == nil {
		return errors.New("宿主尚未就绪")
	}
	rec := findProject(reg, id)
	if rec == nil {
		return fmt.Errorf("项目 %s 不存在", id)
	}
	rec.Name = name
	return saveRegistry(dataDir, reg)
}

// SetProjectPinned 置顶/取消置顶。
func (h *Host) SetProjectPinned(id string, pinned bool) error {
	h.regMu.Lock()
	defer h.regMu.Unlock()
	reg, dataDir := h.registryState()
	if reg == nil {
		return errors.New("宿主尚未就绪")
	}
	rec := findProject(reg, id)
	if rec == nil {
		return fmt.Errorf("项目 %s 不存在", id)
	}
	rec.Pinned = pinned
	return saveRegistry(dataDir, reg)
}

// RemoveProject 从列表移除项目；deleteData=true 时同时删除该项目的数据目录。
// 不允许移除当前项目（需先切换到其它项目）。
func (h *Host) RemoveProject(id string, deleteData bool) error {
	h.regMu.Lock()
	defer h.regMu.Unlock()
	reg, dataDir := h.registryState()
	if reg == nil || dataDir == "" {
		return errors.New("宿主尚未就绪")
	}
	idx := -1
	for i := range reg.Projects {
		if reg.Projects[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("项目 %s 不存在", id)
	}
	rec := reg.Projects[idx]
	// 当前项目默认不允许移除；只有目录已失效时才放行，避免用户被“不能移除当前项目”困住。
	if reg.ActiveID == id && projectDirAvailable(rec) {
		return errors.New("不能移除当前项目，请先切换到其它项目")
	}
	reg.Projects = append(reg.Projects[:idx], reg.Projects[idx+1:]...)
	if reg.ActiveID == id {
		reg.ActiveID = ""
	}
	if err := saveRegistry(dataDir, reg); err != nil {
		return err
	}
	if deleteData {
		if err := os.RemoveAll(projectDirs(dataDir, rec).Root); err != nil {
			return fmt.Errorf("删除项目数据目录失败: %w", err)
		}
	}
	return nil
}

// registryState 取注册表与数据目录（内部短暂持 h.mu；调用方通常已持有 regMu）。
func (h *Host) registryState() (*projectRegistry, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.registry, h.dataDir
}

// rememberSession 把当前会话写回项目记录（失败不影响会话切换本身）。
func (h *Host) rememberSession(sid string) {
	if sid == "" || !session.ValidID(sid) {
		return
	}
	h.mu.Lock()
	pid := h.projectID
	h.mu.Unlock()
	if pid == "" {
		return
	}
	h.regMu.Lock()
	defer h.regMu.Unlock()
	reg, dataDir := h.registryState()
	if reg == nil || dataDir == "" {
		return
	}
	rec := findProject(reg, pid)
	if rec == nil || rec.LastSession == sid {
		return
	}
	rec.LastSession = sid
	_ = saveRegistry(dataDir, reg)
}

// openProject 是 OpenProject/RelocateProject 的共用实现；force=true 时即使目标是
// 当前项目也重新拉起（重定位改路径后必须重建工作区根）。
func (h *Host) openProject(id string, force bool) (ProjectDto, error) {
	h.switchMu.Lock()
	defer h.switchMu.Unlock()

	h.mu.Lock()
	switching := h.switching
	busy := h.busy
	mgr := h.mgr
	runtimeDir := h.execDir
	dataDir := h.dataDir
	legacy := h.legacyLayout
	legacyDefaultID := h.legacyDefaultID
	h.mu.Unlock()

	if switching {
		return ProjectDto{}, errors.New("正在切换项目，请稍候")
	}
	if busy {
		return ProjectDto{}, errors.New("当前回合进行中，请先中断再切换项目")
	}

	h.regMu.Lock()
	reg := h.registry
	if reg == nil {
		h.regMu.Unlock()
		return ProjectDto{}, errors.New("宿主尚未就绪")
	}
	target := findProject(reg, id)
	if target == nil {
		h.regMu.Unlock()
		return ProjectDto{}, fmt.Errorf("项目 %s 不存在", id)
	}
	targetCopy := *target
	activeID := reg.ActiveID
	var prevCopy *projectRecord
	if prev := findProject(reg, activeID); prev != nil {
		c := *prev
		prevCopy = &c
	}
	h.regMu.Unlock()

	if !projectDirAvailable(targetCopy) {
		return ProjectDto{}, fmt.Errorf("项目目录不存在：%s，请先重新定位", targetCopy.Path)
	}
	if !force && prevCopy != nil && prevCopy.ID == targetCopy.ID && h.isReady() {
		return projectDto(targetCopy, activeID), nil
	}
	if n := runningBackgroundWork(mgr); n > 0 {
		return ProjectDto{}, fmt.Errorf("有 %d 个后台任务/定时任务正在运行，请先处理后再切换项目", n)
	}

	// 切换前把当前会话记到旧项目上，切回来时能直接回到它（默认会话也记，避免
	// 「没手动切过会话」就丢掉上次位置）。
	h.mu.Lock()
	currentSession := h.sessionID
	h.mu.Unlock()
	if currentSession != "" {
		h.rememberSession(currentSession)
	}

	h.mu.Lock()
	h.switching = true
	h.ready = false
	h.initErr = ""
	h.mu.Unlock()
	h.emitStateEvent()

	if err := h.relaunch(prevCopy, targetCopy, runtimeDir, dataDir, legacy, legacyDefaultID); err != nil {
		h.mu.Lock()
		h.switching = false
		h.ready = true
		h.initErr = err.Error()
		h.mu.Unlock()
		h.emitStateEvent()
		return ProjectDto{}, err
	}

	h.regMu.Lock()
	reg.ActiveID = targetCopy.ID
	if rec := findProject(reg, targetCopy.ID); rec != nil {
		rec.LastOpenedAt = time.Now().Unix()
	}
	_ = saveRegistry(dataDir, reg)
	h.regMu.Unlock()

	h.mu.Lock()
	h.switching = false
	h.ready = true
	h.initErr = ""
	h.mu.Unlock()
	h.emitStateEvent()
	return projectDto(targetCopy, targetCopy.ID), nil
}

func (h *Host) isReady() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ready && h.initErr == ""
}

// relaunch 关闭旧 Manager 后按目标项目重建；失败时用 prev 回滚。
// 调用方必须持有 switchMu。
func (h *Host) relaunch(prev *projectRecord, next projectRecord, runtimeDir, dataDir string, legacy bool, legacyDefaultID string) error {
	h.mu.Lock()
	mgr := h.mgr
	h.mgr = nil
	h.agent = nil
	h.mu.Unlock()
	if mgr != nil {
		mgr.Shutdown()
	}

	err := h.launch(launchConfig{
		runtimeDir:      runtimeDir,
		dataDir:         dataDir,
		project:         next,
		legacy:          legacy,
		legacyDefaultID: legacyDefaultID,
		// 切换是运行期动作：失败原样回滚，绝不动用户配置（healConfig=false）；
		// 同时按「继续会话」处理，让 history_injection=-1 不吞掉刚聊完的上下文。
		healConfig:      false,
		continueSession: true,
	})
	if err == nil {
		return nil
	}
	if prev == nil {
		return err
	}
	h.mu.Lock()
	h.mgr = nil
	h.agent = nil
	h.mu.Unlock()
	if rerr := h.launch(launchConfig{
		runtimeDir:      runtimeDir,
		dataDir:         dataDir,
		project:         *prev,
		legacy:          legacy,
		legacyDefaultID: legacyDefaultID,
		healConfig:      false,
		continueSession: true,
	}); rerr != nil {
		return fmt.Errorf("切换失败（%v），回滚原项目也失败（%v），请重启应用", err, rerr)
	}
	return fmt.Errorf("切换失败，已回到原项目：%w", err)
}

// runningBackgroundWork 统计运行中的后台任务与定时任务；切换会 Shutdown 掉它们。
func runningBackgroundWork(mgr *core.Manager) int {
	if mgr == nil {
		return 0
	}
	n := 0
	for _, j := range mgr.ListJobs() {
		if j.Status == jobs.StatusRunning || j.Status == jobs.StatusStopping {
			n++
		}
	}
	for _, c := range mgr.ListCronJobs() {
		if c != nil && c.LastStatus == "running" {
			n++
		}
	}
	return n
}
