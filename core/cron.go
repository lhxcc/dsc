package core

import (
	"context"
	"encoding/json"
	"fmt"

	"dsc/cron"
)

// CronDoneEvent 定时任务运行落定事件（宿主事件总线发布；域事件，任何 UI/插件可订阅）。
//
// 与 JobDoneEvent 的区别是**送达策略由任务自己声明**：定时任务承担长期、循环的
// 程序性工作，重要性差别很大——一律通知会让分钟级任务每分钟唤醒会话（每次唤醒
// 一轮 LLM 调用），一律不通知则真正要跟进的产出没人知道。故事件总是发布（事实是
// 「一次运行落定了」），而「是否该把模型叫醒」看 Job.Notify，由消费方过滤。
const CronDoneEvent EventName = "cron/done"

// cronDir 返回定时任务存储目录：CronDir 非空时优先，否则 <ExecDir>/cron。
func (m *Manager) cronDir() string {
	if m.config != nil && m.config.CronDir != "" {
		return m.config.CronDir
	}
	return PJoin(m.config.ExecDir, "cron")
}

// StartCron 启动 cron 定时任务调度器。任务执行经 subagent 工具走宿主工具流水线
// （沙箱/审批门/策略插件裁决含 timeout-policy 的活跃续命超时），不占用主 agent
// 的交互会话；任务定义持久化于 cronDir()（默认 ExecDir/cron/cron.json）。
func (m *Manager) StartCron() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cronScheduler != nil {
		return fmt.Errorf("cron: scheduler already started")
	}
	store, err := cron.NewStore(m.cronDir())
	if err != nil {
		return fmt.Errorf("cron: %w", err)
	}
	sch := cron.NewScheduler(store, m.runCronJob, 0)
	// 落定事件：携带落定后的任务快照（含 last_status / last_output）。
	// 这里不做 Notify 过滤——事件是事实，过滤属于「叫醒谁」的送达策略（见 CronDoneEvent）。
	sch.OnDone(func(j *cron.Job) {
		m.events.Emit(CronDoneEvent, EventContext{Data: *j})
	})
	if err := sch.Start(); err != nil {
		return fmt.Errorf("cron: %w", err)
	}
	m.cronScheduler = sch
	m.logger.Info("cron scheduler started", "dir", m.cronDir())
	return nil
}

// StopCron 停止任务调度器（运行中的任务自带超时，独立于调度器）。
// 调用方需自行持有/不持有 m.mu——Shutdown 内部直接操作，避免重复加锁。
func (m *Manager) StopCron() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopCronLocked()
}

func (m *Manager) stopCronLocked() {
	if m.cronScheduler != nil {
		m.cronScheduler.Stop()
		m.cronScheduler = nil
	}
}

// runCronJob 任务执行器：把任务的 prompt 经 subagent 工具走宿主工具流水线执行——
// 与模型发起的 subagent 调用同一裁决路径（含 timeout-policy 的活跃续命超时），
// 无旁路。子代理内部工具调用照旧携带 ApprovalPolicy=never。
func (m *Manager) runCronJob(ctx context.Context, job *cron.Job) (string, error) {
	args, err := json.Marshal(struct {
		Prompt        string `json:"prompt"`
		MaxIterations int    `json:"max_iterations,omitempty"`
	}{Prompt: job.Prompt, MaxIterations: job.MaxIterations})
	if err != nil {
		return "", fmt.Errorf("cron: marshal subagent args: %w", err)
	}
	return m.ExecuteTool(ctx, "subagent", args)
}

// AddCronJob 新增定时任务。
func (m *Manager) AddCronJob(j *cron.Job) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cronScheduler == nil {
		return fmt.Errorf("cron: scheduler not started")
	}
	return m.cronScheduler.Add(j)
}

// RemoveCronJob 删除定时任务。
func (m *Manager) RemoveCronJob(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cronScheduler == nil {
		return fmt.Errorf("cron: scheduler not started")
	}
	return m.cronScheduler.Remove(id)
}

// ListCronJobs 列出全部定时任务。
func (m *Manager) ListCronJobs() []*cron.Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cronScheduler == nil {
		return nil
	}
	return m.cronScheduler.List()
}

// SetCronJobNotify 设置任务完成时是否即时通知模型（由任务自己声明重要性）。
func (m *Manager) SetCronJobNotify(id string, notify bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cronScheduler == nil {
		return fmt.Errorf("cron: scheduler not started")
	}
	return m.cronScheduler.SetNotify(id, notify)
}

// SetCronJobEnabled 启用/停用定时任务。
func (m *Manager) SetCronJobEnabled(id string, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cronScheduler == nil {
		return fmt.Errorf("cron: scheduler not started")
	}
	return m.cronScheduler.SetEnabled(id, enabled)
}
