package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"dsc/core"
	"dsc/cron"
	"dsc/jobs"

	"gopkg.in/yaml.v3"
)

// 管理面 RPC：后台任务、定时任务、技能、配置档、插件管理。
//
// 与斜杆命令共用同一套实现（slash.go 的文本渲染调用这里的方法），
// 页面既可以用结构化 DTO 渲染面板，也可以直接走斜杆命令拿到文本。

// manager 返回当前的插件管理器（未就绪时为 nil）。
func (h *Host) manager() *core.Manager {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.mgr
}

// ===== 后台任务 =====

func formatRFC3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

func formatUnixMilli(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).Format(time.RFC3339)
}

func jobToDTO(s jobs.JobSnapshot) JobDto {
	return JobDto{
		ID:               s.ID,
		Kind:             s.Kind,
		Label:            s.Label,
		OutputLimitBytes: s.OutputLimitBytes,
		Owner:            s.Owner,
		Status:           string(s.Status),
		Detail:           s.Detail,
		StartedAt:        formatRFC3339(s.StartedAt),
		FinishedAt:       formatRFC3339(s.FinishedAt),
		Reported:         s.Reported,
		Awaited:          s.Awaited,
	}
}

// Jobs 列出全部后台任务快照。
func (h *Host) Jobs() []JobDto {
	mgr := h.manager()
	out := []JobDto{}
	if mgr == nil {
		return out
	}
	for _, s := range mgr.ListJobs() {
		out = append(out, jobToDTO(s))
	}
	return out
}

// JobOutput 读取一个后台任务的输出与当前状态。
func (h *Host) JobOutput(id string) (JobReadDto, error) {
	mgr := h.manager()
	if mgr == nil {
		return JobReadDto{}, errors.New("插件管理器不可用")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return JobReadDto{}, errors.New("用法: /jobs output <id>")
	}
	rd, err := mgr.ReadJob(id)
	if err != nil {
		return JobReadDto{}, fmt.Errorf("读取失败: %w", err)
	}
	return JobReadDto{
		Text:         rd.Text,
		Partial:      rd.Partial,
		PartialBytes: rd.PartialBytes,
		Streaming:    rd.Streaming,
		Tailable:     rd.Tailable,
		LastActivity: formatRFC3339(rd.LastActivity),
		Snapshot:     jobToDTO(rd.Snapshot),
	}, nil
}

// KillJob 请求取消一个后台任务。
func (h *Host) KillJob(id, reason string) (KillResultDto, error) {
	mgr := h.manager()
	if mgr == nil {
		return KillResultDto{}, errors.New("插件管理器不可用")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return KillResultDto{}, errors.New("用法: /jobs kill <id> [reason]")
	}
	res, err := mgr.KillJob(id, strings.TrimSpace(reason))
	if err != nil {
		return KillResultDto{}, fmt.Errorf("取消失败: %w", err)
	}
	if res == jobs.KillAlreadyFinished {
		return KillResultDto{Message: "job " + id + " 已结束（无需取消）", Killed: false}, nil
	}
	return KillResultDto{Message: "已请求取消 job " + id, Killed: true}, nil
}

// ===== 定时任务 =====

func cronToDTO(j *cron.Job) CronDto {
	if j == nil {
		return CronDto{}
	}
	return CronDto{
		ID:            j.ID,
		Name:          j.Name,
		Cron:          j.Cron,
		Prompt:        j.Prompt,
		Enabled:       j.Enabled,
		Notify:        j.Notify,
		MaxIterations: j.MaxIterations,
		CreatedAt:     formatUnixMilli(j.CreatedAt),
		LastRunAt:     formatUnixMilli(j.LastRunAt),
		LastStatus:    j.LastStatus,
		LastOutput:    j.LastOutput,
		LastError:     j.LastError,
	}
}

// CronList 列出全部定时任务。
func (h *Host) CronList() []CronDto {
	mgr := h.manager()
	out := []CronDto{}
	if mgr == nil {
		return out
	}
	for _, j := range mgr.ListCronJobs() {
		out = append(out, cronToDTO(j))
	}
	return out
}

// CronAdd 新增定时任务（cronExpr 为标准 5 段 cron 表达式）。
func (h *Host) CronAdd(cronExpr, prompt string, notify bool) (CronDto, error) {
	mgr := h.manager()
	if mgr == nil {
		return CronDto{}, errors.New("插件管理器不可用")
	}
	cronExpr = strings.TrimSpace(cronExpr)
	prompt = strings.TrimSpace(prompt)
	if cronExpr == "" || prompt == "" {
		return CronDto{}, errors.New("用法: /cron add [--notify] <cron(5 段)> <prompt>")
	}
	j := &cron.Job{
		Name:    "cron-" + strconv.FormatInt(time.Now().UnixMilli(), 10),
		Cron:    cronExpr,
		Prompt:  prompt,
		Enabled: true,
		Notify:  notify,
	}
	if err := mgr.AddCronJob(j); err != nil {
		return CronDto{}, fmt.Errorf("添加任务失败: %w", err)
	}
	return cronToDTO(j), nil
}

// CronRemove 删除一个定时任务。
func (h *Host) CronRemove(id string) error {
	mgr := h.manager()
	if mgr == nil {
		return errors.New("插件管理器不可用")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("用法: /cron remove <任务 id>")
	}
	if err := mgr.RemoveCronJob(id); err != nil {
		return fmt.Errorf("删除任务失败: %w", err)
	}
	return nil
}

// CronSetEnabled 启用/停用一个定时任务。
func (h *Host) CronSetEnabled(id string, enabled bool) error {
	mgr := h.manager()
	if mgr == nil {
		return errors.New("插件管理器不可用")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("用法: /cron on|off <任务 id>")
	}
	if err := mgr.SetCronJobEnabled(id, enabled); err != nil {
		return fmt.Errorf("切换任务状态失败: %w", err)
	}
	return nil
}

// CronSetNotify 设置定时任务跑完后是否即时通知模型。
func (h *Host) CronSetNotify(id string, notify bool) error {
	mgr := h.manager()
	if mgr == nil {
		return errors.New("插件管理器不可用")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("用法: /cron notify <任务 id> on|off")
	}
	if err := mgr.SetCronJobNotify(id, notify); err != nil {
		return fmt.Errorf("设置完成通知失败: %w", err)
	}
	return nil
}

// ===== 技能 =====

// readSkillFrontmatter 解析技能 Markdown 可选 frontmatter 的 name/description。
func readSkillFrontmatter(path, fallback string) (string, string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", ""
	}
	content := string(data)
	name, desc := fallback, ""
	if strings.HasPrefix(content, "---") {
		rest := strings.TrimPrefix(content, "---")
		if strings.HasPrefix(rest, "\n") {
			rest = rest[1:]
		}
		if end := strings.Index(rest, "\n---"); end > 0 {
			var fm struct {
				Name        string `yaml:"name"`
				Description string `yaml:"description"`
			}
			if err := yaml.Unmarshal([]byte(rest[:end]), &fm); err == nil {
				if strings.TrimSpace(fm.Name) != "" {
					name = strings.TrimSpace(fm.Name)
				}
				desc = strings.TrimSpace(fm.Description)
			}
		}
	}
	if desc == "" {
		desc = "(no description)"
	}
	return name, desc
}

// scanSkillSection 扫描单个技能子目录（builtin/ 或 installed/）。
func scanSkillSection(dir string) []SkillDto {
	var out []SkillDto
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if e.IsDir() {
			p := core.PJoin(dir, e.Name(), "SKILL.md")
			if info, serr := os.Stat(p); serr == nil && !info.IsDir() {
				if name, desc := readSkillFrontmatter(p, e.Name()); name != "" {
					out = append(out, SkillDto{Name: name, Description: desc})
				}
			}
			continue
		}
		if !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			continue
		}
		_, fname := core.PSplit(e.Name())
		name := fname
		if i := strings.LastIndexByte(fname, '.'); i > 0 {
			name = fname[:i]
		}
		if n, desc := readSkillFrontmatter(core.PJoin(dir, e.Name()), name); n != "" {
			out = append(out, SkillDto{Name: n, Description: desc})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Skills 列出内置与外置技能（目录解析统一在 core.SkillsDir）。
func (h *Host) Skills() SkillsDto {
	h.mu.Lock()
	execDir := h.execDir
	h.mu.Unlock()
	dir := core.SkillsDir(execDir)
	out := SkillsDto{}
	if builtin := scanSkillSection(core.PJoin(dir, "builtin")); len(builtin) > 0 {
		out.Sections = append(out.Sections, SkillSection{
			Title: fmt.Sprintf("内置技能（%d）：", len(builtin)),
			Items: builtin,
		})
		out.Total += len(builtin)
	}
	if installed := scanSkillSection(core.PJoin(dir, "installed")); len(installed) > 0 {
		out.Sections = append(out.Sections, SkillSection{
			Title: fmt.Sprintf("外置技能（%d）：", len(installed)),
			Items: installed,
		})
		out.Total += len(installed)
	}
	return out
}

// ===== 配置档 =====

// ConfigProfiles 列出 config/ 下可切换的配置档（config.<name>.yaml）。
func (h *Host) ConfigProfiles() (ConfigProfilesDto, error) {
	mgr := h.manager()
	if mgr == nil {
		return ConfigProfilesDto{}, errors.New("插件管理器不可用")
	}
	items, err := mgr.ListConfigProfiles()
	if err != nil {
		return ConfigProfilesDto{}, fmt.Errorf("读取配置档失败: %w", err)
	}
	out := ConfigProfilesDto{Profiles: make([]ConfigProfileDto, 0, len(items))}
	for _, it := range items {
		out.Profiles = append(out.Profiles, ConfigProfileDto{
			Name:     it.Name,
			Path:     it.Path,
			Size:     it.Size,
			Modified: it.Modified.Format("2006-01-02 15:04"),
			Active:   it.Active,
		})
	}
	return out, nil
}

// SwitchConfigProfile 把指定配置档写回生效的 config.yaml（备份 + 原子替换）。
// 整份配置无法热生效：调用方须提示用户重启桌面版。
func (h *Host) SwitchConfigProfile(name string) (ConfigSwitchDto, error) {
	mgr := h.manager()
	if mgr == nil {
		return ConfigSwitchDto{}, errors.New("插件管理器不可用")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return ConfigSwitchDto{}, errors.New("用法: /config <配置档名>")
	}
	backup, err := mgr.SwitchConfigProfile(name)
	if err != nil {
		return ConfigSwitchDto{}, fmt.Errorf("切换配置失败: %w", err)
	}
	return ConfigSwitchDto{
		Name:    name,
		Backup:  backup,
		Message: configSwitchMessage(name, backup),
	}, nil
}

// configSwitchMessage 切换配置档后的提示文案（需重启生效）。
func configSwitchMessage(name, backup string) string {
	if backup == "" {
		return fmt.Sprintf("配置已切换为 %s。请重启桌面版以加载新配置。", name)
	}
	return fmt.Sprintf("配置已切换为 %s（原配置已备份到 %s）。请重启桌面版以加载新配置。", name, backup)
}

// ===== 插件管理 =====

// PluginAdmin 执行一条插件管理子命令（走宿主工具流水线，与模型同一实现）。
func (h *Host) PluginAdmin(ctx context.Context, sub string, argv []string) (PluginAdminResult, error) {
	sub = normalizePluginSub(sub)
	if sub == "help" || sub == "" {
		return PluginAdminResult{Sub: "help", Text: pluginAdminUsage()}, nil
	}
	spec := pluginAdminSubs[sub]
	pos, opts, err := parsePluginArgs(argv)
	if err != nil {
		return PluginAdminResult{Sub: sub, Text: pluginAdminUsage()}, err
	}
	args, err := spec.build(pos, opts)
	if err != nil {
		return PluginAdminResult{Sub: sub, Text: pluginAdminUsage()}, fmt.Errorf("用法: /plugin %s", spec.usage)
	}
	mgr := h.manager()
	if mgr == nil {
		return PluginAdminResult{Sub: sub}, errors.New("插件管理器不可用")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cctx, cancel := context.WithTimeout(ctx, pluginAdminTimeout)
	defer cancel()
	// 用户手打命令即授权（WithUserGrant）；approval=never 同时满足工具能力闸门。
	cctx = core.WithUserGrant(core.WithApprovalPolicy(cctx, "never"))
	raw, _ := json.Marshal(args)
	text, err := mgr.ExecuteTool(cctx, spec.tool, raw)
	if err != nil {
		return PluginAdminResult{Sub: sub, Text: text}, err
	}
	return parsePluginAdminResult(sub, text), nil
}
