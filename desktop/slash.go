package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"dsc/core"
	"dsc/cron"
)

// 斜杆命令分发（对齐 TUI 的内置命令集），返回给页面的文本作为 system 帧推送。
//
// 纯显示类操作（/clear、/quit、/exit）由页面本地拦截；宿主收到时静默返回空输出，
// 保证「谁处理谁负责」不依赖页面是否拦截。
func (h *Host) runSlash(ctx context.Context, cmd string) (string, error) {
	cmd = strings.TrimSpace(cmd)
	if ctx == nil {
		ctx = context.Background()
	}
	mgr := h.manager()
	if mgr != nil {
		mgr.HostLogger().Info("slash command invoked", "cmd", cmd)
	}

	switch cmd {
	case "/help":
		return h.Help().Text, nil
	case "/clear", "/quit", "/exit":
		return "", nil
	case "/skills":
		return renderSkillsText(h.Skills()), nil
	case "/sessions":
		return h.sessionsText(mgr)
	case "/plan", "/plan on":
		if err := h.SetPlan(true); err != nil {
			return "", err
		}
		return "已进入 plan 模式：先探索与设计，再经 exit_plan_mode 呈现完整计划。", nil
	case "/plan off":
		if err := h.SetPlan(false); err != nil {
			return "", err
		}
		return "已退出 plan 模式。", nil
	case "/export":
		return h.exportText(mgr)
	case "/config":
		return h.configListText()
	case "/plugins":
		res, err := h.PluginAdmin(ctx, "list", nil)
		return pluginAdminOut(res, err)
	case "/crons":
		if mgr == nil {
			return "", errors.New("插件管理器不可用")
		}
		return renderCronsText(mgr.ListCronJobs()), nil
	case "/cron":
		return "", errors.New("用法: /cron list（= /crons）、add [--notify] <cron(5 段)> <prompt>、remove <id>、on|off <id>、notify <id> on|off")
	case "/session":
		return "", errors.New("用法: /session <会话 id>，或 /session new，或 /session delete <id>")
	case "/mode":
		return "", errors.New("用法: /mode <name>（name 来自 config/presets/<name>.yaml）")
	case "/settings":
		return "", errors.New("用法: /settings history <N|off|unlimited>")
	}

	if strings.HasPrefix(cmd, "/mode ") {
		mode := strings.TrimSpace(strings.TrimPrefix(cmd, "/mode "))
		if mode == "" || strings.ContainsAny(mode, " \t\n") {
			return "", errors.New("用法: /mode <name>（name 来自 config/presets/<name>.yaml）")
		}
		if err := h.SetMode(mode); err != nil {
			return "", err
		}
		return modeSwitchMessage(mode), nil
	}

	if strings.HasPrefix(cmd, "/plan ") {
		return "", errors.New("用法: /plan on | off")
	}

	if strings.HasPrefix(cmd, "/session ") {
		return h.sessionCommand(strings.TrimSpace(strings.TrimPrefix(cmd, "/session ")))
	}

	if strings.HasPrefix(cmd, "/config ") {
		arg := strings.TrimSpace(strings.TrimPrefix(cmd, "/config "))
		if arg == "" || arg == "list" {
			return h.configListText()
		}
		dto, err := h.SwitchConfigProfile(arg)
		if err != nil {
			return "", err
		}
		return dto.Message, nil
	}

	if cmd == "/plugin" || strings.HasPrefix(cmd, "/plugin ") {
		argv := strings.Fields(strings.TrimPrefix(cmd, "/plugin"))
		sub, args := "list", []string(nil)
		if len(argv) > 0 {
			sub, args = argv[0], argv[1:]
		}
		res, err := h.PluginAdmin(ctx, sub, args)
		return pluginAdminOut(res, err)
	}

	if strings.HasPrefix(cmd, "/cron ") {
		return h.cronCommand(strings.TrimSpace(strings.TrimPrefix(cmd, "/cron ")))
	}

	if cmd == "/jobs" || strings.HasPrefix(cmd, "/jobs ") {
		return h.jobsText(strings.TrimSpace(strings.TrimPrefix(cmd, "/jobs")))
	}

	if cmd == "/sandbox" || strings.HasPrefix(cmd, "/sandbox ") {
		arg := strings.TrimSpace(strings.TrimPrefix(cmd, "/sandbox"))
		_, label, ok := parseSandboxArg(arg)
		if !ok {
			return "", errors.New("用法: /sandbox read-only | workspace | full-access（on/off 为 read-only/full-access 别名）")
		}
		if err := h.SetSandbox(arg); err != nil {
			return "", err
		}
		return "已切换沙箱策略为 " + label + "。", nil
	}

	if cmd == "/approval" || strings.HasPrefix(cmd, "/approval ") {
		arg := strings.TrimSpace(strings.TrimPrefix(cmd, "/approval"))
		label, ok := parseApprovalArg(arg)
		if !ok {
			return "", errors.New("用法: /approval ask | never（on/off 为 ask/never 别名）")
		}
		if err := h.SetApproval(arg); err != nil {
			return "", err
		}
		return "已切换审批策略为 " + label + "。", nil
	}

	if strings.HasPrefix(cmd, "/settings ") {
		rest := strings.TrimSpace(strings.TrimPrefix(cmd, "/settings "))
		sub, arg, _ := strings.Cut(rest, " ")
		if strings.TrimSpace(sub) != "history" {
			return "", errors.New("用法: /settings history <N|off|unlimited>（N 为注入最近 N 条；off 不注入；unlimited/on 不限制）")
		}
		count, err := parseHistoryInjection(arg)
		if err != nil {
			return "", errors.New("用法: /settings history <N|off|unlimited>（N 为注入最近 N 条；off 不注入；unlimited/on 不限制）")
		}
		if err := h.SetHistoryLimit(count); err != nil {
			return "", err
		}
		return "历史注入已设置为 " + historyInjectionLabel(count) + "，并已持久化到配置。", nil
	}

	// 非内置命令：看是否有插件声明过该名字（声明在插件、转发在宿主）。
	if name, args, ok := splitSlashCommand(cmd); ok && mgr != nil && mgr.HasCommand(name) {
		res, err := h.RunCommand(ctx, name, args)
		if err != nil {
			if strings.TrimSpace(res.Text) != "" {
				return "", fmt.Errorf("%s（%w）", strings.TrimSpace(res.Text), err)
			}
			return "", err
		}
		return res.Text, nil
	}
	return "", fmt.Errorf("未知命令 %s（/help 查看可用命令）", cmd)
}

// splitSlashCommand 拆分 "/name rest" → (name, rest)。
func splitSlashCommand(cmd string) (name, args string, ok bool) {
	t := strings.TrimPrefix(strings.TrimSpace(cmd), "/")
	if t == "" {
		return "", "", false
	}
	if i := strings.IndexAny(t, " \t"); i >= 0 {
		return t[:i], strings.TrimSpace(t[i+1:]), true
	}
	return t, "", true
}

func pluginAdminOut(res PluginAdminResult, err error) (string, error) {
	if err != nil {
		sub := res.Sub
		if sub == "" {
			sub = "?"
		}
		if strings.TrimSpace(res.Text) != "" {
			return "", fmt.Errorf("/plugin %s 失败: %w\n%s", sub, err, strings.TrimSpace(res.Text))
		}
		return "", fmt.Errorf("/plugin %s 失败: %w", sub, err)
	}
	return res.Text, nil
}

// ===== 模式 / 策略 / 设置的名称与文案 =====

// modeHint 返回模式对应的中文提示；未知模式（用户新增的 preset）回退到通用提示。
func modeHint(mode string) string {
	switch mode {
	case core.ModeMinimal:
		return "切换至极简模式"
	case core.ModeStandard:
		return "切换至标准模式"
	case core.ModeCreation:
		return "切换至创造模式（可经宿主内脚本插件创造 LUA 插件）"
	case core.ModePTC:
		return "引导用 run_code 写 Lua 一把过组合多步"
	}
	return "切换至 " + mode + " 模式"
}

// modeSwitchMessage 返回模式切换成功后的提示文案。
func modeSwitchMessage(mode string) string {
	switch mode {
	case core.ModeMinimal:
		return "已切换至极简模式 (minimal)。"
	case core.ModeStandard:
		return "已切换至标准模式 (standard)。"
	case core.ModeCreation:
		return "已切换至创造模式 (creation)：可经宿主内脚本插件跨写 LUA 插件（参考 lua-core-creator 技能）。"
	case core.ModePTC:
		return "已切换至 PTC 模式 (ptc)：引导用 run_code 写 Lua 一把过组合多步。"
	}
	return "已切换至 " + mode + " 模式。可用 presets/" + mode + ".yaml 自定义此模式行为。"
}

// sandboxPolicyName 把沙箱策略枚举转成策略名（read-only / workspace-write / full-access）。
func sandboxPolicyName(p core.SandboxPolicy) string {
	switch p {
	case core.SandboxReadOnly:
		return "read-only"
	case core.SandboxFullAccess:
		return "full-access"
	default:
		return "workspace-write"
	}
}

// parseSandboxArg 解析 /sandbox 参数并返回策略与展示文案。
func parseSandboxArg(arg string) (policy core.SandboxPolicy, label string, ok bool) {
	switch strings.TrimSpace(strings.ToLower(arg)) {
	case "", "on", "read-only", "readonly":
		return core.SandboxReadOnly, "read-only（只读，拒绝一切文件写操作）", true
	case "workspace", "workspace-write":
		return core.SandboxWorkspaceWrite, "workspace-write（仅允许 workspace 内写）", true
	case "off", "full-access", "full", "full_access":
		return core.SandboxFullAccess, "full-access（整个文件系统皆可写）", true
	}
	return core.SandboxWorkspaceWrite, "", false
}

// parseApprovalArg 解析 /approval 参数并返回展示文案。
func parseApprovalArg(arg string) (label string, ok bool) {
	switch strings.TrimSpace(strings.ToLower(arg)) {
	case "", "on", "ask":
		return "ask（经评审通道询问）", true
	case "off", "never":
		return "never（自动拒绝、不问人）", true
	}
	return "", false
}

// parseHistoryInjection 解析 /settings history 的参数（DSC 三值语义）：
//
//	off / -1 / 任意负数 → -1（不注入恢复历史）
//	unlimited / on / default / 0 / 缺省 → 0（未定义，按默认处理 = 不限制）
//	正整数 N → 注入恢复历史中最近 N 条
func parseHistoryInjection(arg string) (int, error) {
	arg = strings.TrimSpace(strings.ToLower(arg))
	switch arg {
	case "", "on", "unlimited", "default", "0":
		return 0, nil
	case "off", "-1":
		return -1, nil
	}
	n, err := strconv.Atoi(arg)
	if err != nil {
		return 0, fmt.Errorf("invalid history injection count %q", arg)
	}
	if n < 0 {
		return -1, nil
	}
	return n, nil
}

// historyInjectionLabel 渲染历史注入设置的可读描述。
func historyInjectionLabel(count int) string {
	switch {
	case count < 0:
		return "不注入恢复历史（off）"
	case count == 0:
		return "不限制（默认）"
	default:
		return fmt.Sprintf("最近 %d 条", count)
	}
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}

// ===== 文本渲染 =====

func (h *Host) sessionCommand(rest string) (string, error) {
	switch {
	case rest == "":
		return "", errors.New("用法: /session <会话 id>，或 /session new，或 /session delete <id>")
	case rest == "new":
		id, err := h.NewSession()
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("已新建并切换到会话 %s。", id), nil
	case strings.HasPrefix(rest, "delete "):
		id := strings.TrimSpace(strings.TrimPrefix(rest, "delete "))
		if id == "" {
			return "", errors.New("用法: /session delete <会话 id>")
		}
		if err := h.DeleteSession(id); err != nil {
			return "", err
		}
		return fmt.Sprintf("已删除会话 %s。", id), nil
	default:
		target := rest
		if target == "default" {
			if m := h.manager(); m != nil {
				target = m.DefaultSessionID()
			}
		}
		if err := h.SwitchSession(target); err != nil {
			return "", err
		}
		return fmt.Sprintf("已切换到会话 %s。", target), nil
	}
}

func (h *Host) sessionsText(mgr *core.Manager) (string, error) {
	if mgr == nil {
		return "", errors.New("插件管理器不可用")
	}
	summaries, err := mgr.ListSessions()
	if err != nil {
		return "", fmt.Errorf("列出会话失败: %w", err)
	}
	if len(summaries) == 0 {
		return "（暂无会话）", nil
	}
	var b strings.Builder
	for _, s := range summaries {
		fmt.Fprintf(&b, "  %s · %d 事件", s.ID, s.Events)
		if s.Preview != "" {
			b.WriteString(" · " + s.Preview)
		}
		b.WriteString("\n")
	}
	b.WriteString("切换: /session <id>（如 /session session-3）")
	return b.String(), nil
}

func (h *Host) exportText(mgr *core.Manager) (string, error) {
	if mgr == nil {
		return "", errors.New("插件管理器不可用")
	}
	h.mu.Lock()
	sid := h.sessionID
	h.mu.Unlock()
	path, err := mgr.ExportSession(sid)
	if err != nil {
		return "", fmt.Errorf("导出会话失败: %w", err)
	}
	return fmt.Sprintf("已导出会话 %s 到 %s", sid, strings.ReplaceAll(path, `\`, "/")), nil
}

func (h *Host) configListText() (string, error) {
	dto, err := h.ConfigProfiles()
	if err != nil {
		return "", err
	}
	if len(dto.Profiles) == 0 {
		return "未找到可切换的配置档。把另一份配置放在 config/ 下、命名为 config.<名称>.yaml 即可（config.example.yaml 这类模板会被忽略）。", nil
	}
	var b strings.Builder
	b.WriteString("可切换的配置档（/config <名称> 切换，需重启生效）：")
	for _, p := range dto.Profiles {
		b.WriteString("\n  " + p.Name)
		if p.Active {
			b.WriteString("  [当前]")
		}
		fmt.Fprintf(&b, "  %s  %d B", p.Modified, p.Size)
	}
	return b.String(), nil
}

func renderSkillsText(sk SkillsDto) string {
	if sk.Total == 0 {
		return "尚未安装任何技能。可让模型调用 install_skill 安装，或将 SKILL.md 放入 ./skills/installed 目录。"
	}
	var lines []string
	for i, sec := range sk.Sections {
		if i > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, sec.Title)
		for _, it := range sec.Items {
			lines = append(lines, "  - "+it.Name+" — "+it.Description)
		}
	}
	return strings.Join(lines, "\n")
}

func renderCronsText(list []*cron.Job) string {
	if len(list) == 0 {
		return "（暂无定时任务，可用 /cron add <cron> <prompt> 添加）"
	}
	var b strings.Builder
	for _, j := range list {
		state := "停用"
		if j.Enabled {
			state = "启用"
		}
		last := "-"
		if j.LastStatus != "" {
			last = j.LastStatus
			if j.LastRunAt > 0 {
				last += " @" + time.UnixMilli(j.LastRunAt).Format("15:04")
			}
		}
		fmt.Fprintf(&b, "  %s  %s  [%s]  cron=%s  通知=%s  上次=%s\n",
			j.ID, j.Name, state, j.Cron, onOff(j.Notify), last)
	}
	return strings.TrimRight(b.String(), "\n")
}

func (h *Host) cronCommand(rest string) (string, error) {
	switch {
	case rest == "list":
		mgr := h.manager()
		if mgr == nil {
			return "", errors.New("插件管理器不可用")
		}
		return renderCronsText(mgr.ListCronJobs()), nil
	case strings.HasPrefix(rest, "add "):
		raw := strings.Fields(strings.TrimPrefix(rest, "add "))
		notify := false
		tokens := make([]string, 0, len(raw))
		for _, tk := range raw {
			if tk == "--notify" || tk == "-n" {
				notify = true
				continue
			}
			tokens = append(tokens, tk)
		}
		if len(tokens) < 6 {
			return "", errors.New("用法: /cron add [--notify] <cron(5 段)> <prompt>，如 /cron add --notify \"0 8 * * *\" 写今日日报")
		}
		dto, err := h.CronAdd(strings.Join(tokens[:5], " "), strings.Join(tokens[5:], " "), notify)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("已添加任务 %s（cron: %s，完成通知: %s）。", dto.ID, dto.Cron, onOff(notify)), nil
	case strings.HasPrefix(rest, "remove "):
		id := strings.TrimSpace(strings.TrimPrefix(rest, "remove "))
		if id == "" {
			return "", errors.New("用法: /cron remove <任务 id>")
		}
		if err := h.CronRemove(id); err != nil {
			return "", err
		}
		return fmt.Sprintf("已删除任务 %s。", id), nil
	case strings.HasPrefix(rest, "notify "):
		fields := strings.Fields(strings.TrimPrefix(rest, "notify "))
		if len(fields) != 2 || (fields[1] != "on" && fields[1] != "off") {
			return "", errors.New("用法: /cron notify <任务 id> on|off（该任务跑完是否即时通知模型）")
		}
		notify := fields[1] == "on"
		if err := h.CronSetNotify(fields[0], notify); err != nil {
			return "", err
		}
		return fmt.Sprintf("任务 %s 的完成通知已%s。", fields[0], onOff(notify)), nil
	case strings.HasPrefix(rest, "on ") || strings.HasPrefix(rest, "off "):
		enabled := strings.HasPrefix(rest, "on ")
		id := strings.TrimSpace(strings.TrimPrefix(rest, "on "))
		if !enabled {
			id = strings.TrimSpace(strings.TrimPrefix(rest, "off "))
		}
		if id == "" {
			return "", errors.New("用法: /cron on|off <任务 id>")
		}
		if err := h.CronSetEnabled(id, enabled); err != nil {
			return "", err
		}
		if enabled {
			return fmt.Sprintf("已启用任务 %s。", id), nil
		}
		return fmt.Sprintf("已停用任务 %s。", id), nil
	default:
		return "", errors.New("用法: /cron add <cron> <prompt>，/cron remove <id>，/cron on|off <id>")
	}
}

// jobsText 处理 /jobs 子命令（宿主侧后台任务管理视图，不做 owner 隔离）：
//   - /jobs 或 /jobs list        列出全部后台任务（含 workflow）与状态
//   - /jobs output <id>          读取任务输出与状态
//   - /jobs kill <id> [reason]   请求取消任务
func (h *Host) jobsText(rest string) (string, error) {
	mgr := h.manager()
	if mgr == nil {
		return "", errors.New("插件管理器不可用")
	}
	switch {
	case rest == "" || rest == "list":
		list := mgr.ListJobs()
		if len(list) == 0 {
			return "(没有后台任务)", nil
		}
		var b strings.Builder
		for _, j := range list {
			fmt.Fprintf(&b, "%s [%s] %s — %s", j.ID, j.Kind, j.Status, j.Label)
			if j.Detail != "" {
				fmt.Fprintf(&b, " (%s)", j.Detail)
			}
			if j.Owner != "" {
				fmt.Fprintf(&b, " [owner: %s]", j.Owner)
			}
			b.WriteString("\n")
		}
		return strings.TrimSuffix(b.String(), "\n"), nil
	case strings.HasPrefix(rest, "output "):
		dto, err := h.JobOutput(strings.TrimPrefix(rest, "output "))
		if err != nil {
			return "", err
		}
		return formatJobReadText(dto), nil
	case strings.HasPrefix(rest, "kill "):
		id, reason, _ := strings.Cut(strings.TrimSpace(strings.TrimPrefix(rest, "kill ")), " ")
		res, err := h.KillJob(id, reason)
		if err != nil {
			return "", err
		}
		return res.Message, nil
	default:
		return "", errors.New("用法: /jobs [list|output <id>|kill <id> [reason]]")
	}
}

// formatJobReadText 把一次 job 读取结果渲染成与 TUI 一致的可读文本。
func formatJobReadText(rd JobReadDto) string {
	msg := "job " + rd.Snapshot.ID + " [status: " + rd.Snapshot.Status + "]"
	if rd.Snapshot.Detail != "" {
		msg += " (" + rd.Snapshot.Detail + ")"
	}
	switch {
	case rd.Text != "":
		msg += "\n" + rd.Text
	case rd.Partial != "":
		if rd.PartialBytes > int64(len(rd.Partial)) {
			msg += fmt.Sprintf("\n(最近 %d 字节 / 共 %d 字节；结束后给完整结果)", len(rd.Partial), rd.PartialBytes)
		} else {
			msg += "\n(任务未结束，以下是目前的全部输出)"
		}
		msg += "\n" + rd.Partial
	default:
		msg += "\n(no output yet)"
	}
	if rd.Snapshot.Status == "running" || rd.Snapshot.Status == "stopping" {
		if t, err := time.Parse(time.RFC3339, rd.Snapshot.StartedAt); err == nil && !t.IsZero() {
			msg += "\n已运行 " + time.Since(t).Round(time.Second).String()
		}
		if t, err := time.Parse(time.RFC3339, rd.LastActivity); err == nil && !t.IsZero() {
			msg += "；上次活动 " + time.Since(t).Round(time.Second).String() + " 前"
		}
	}
	return msg
}
