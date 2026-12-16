package core

import (
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// ReasoningEffortEnvKey 是 LLM 插件统一读取的推理强度（思考强度）环境变量名。
// 六个合法档位由 sdk.LLMConfig 映射：anthropic 路径 → 思考 token 预算
// （none 关闭思考），openai 路径 → reasoning_effort 字面量 1:1 透传。
const ReasoningEffortEnvKey = "DSC_REASONING_EFFORT"

// reasoningEffortLevels 是受支持的六档（对齐 sdk.LLMConfig 的统一档位）。
var reasoningEffortLevels = []string{"none", "minimal", "low", "medium", "high", "max"}

// NormalizeReasoningEffort 归一化并校验思考强度；空串表示「未设置（插件默认）」。
func NormalizeReasoningEffort(effort string) (string, error) {
	e := strings.ToLower(strings.TrimSpace(effort))
	if e == "" {
		return "", nil
	}
	for _, v := range reasoningEffortLevels {
		if e == v {
			return e, nil
		}
	}
	return "", fmt.Errorf("无效的思考强度 %q（可选: %s；留空恢复默认）", effort, strings.Join(reasoningEffortLevels, "/"))
}

// activeLLMNameLocked 返回当前活动的 LLM 插件名（agent 声明的 primary，
// 缺省回退加载顺序首个）。需已持有 m.mu（读锁即可）。
func (m *Manager) activeLLMNameLocked() string {
	if m.agentLLMName != "" {
		return m.agentLLMName
	}
	if len(m.llmOrder) > 0 {
		return m.llmOrder[0]
	}
	return ""
}

// ReasoningEffort 返回当前活动 LLM 插件生效的思考强度（未设置返回空串）。
func (m *Manager) ReasoningEffort() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	name := m.activeLLMNameLocked()
	if name == "" {
		return ""
	}
	if e, ok := m.loadedEntries[name]; ok {
		return e.Env[ReasoningEffortEnvKey]
	}
	return ""
}

// SetReasoningEffort 在运行时切换活动 LLM 插件的思考强度（DSC_REASONING_EFFORT）：
//  1. 写回 config.yaml（保留注释与其余内容；空串删除该键即恢复默认）；
//  2. 热重载该 LLM 插件，使新档位立即生效（聚合 LLM 路由每次请求按快照动态取
//     当前已加载的 provider，故换进程后下一轮请求即用新 env）。
//
// 热重载失败时回滚配置并保留旧进程继续服务。调用方须保证当前没有正在进行的
// LLM 请求（切换会终止旧 LLM 子进程）。
func (m *Manager) SetReasoningEffort(effort string) error {
	normalized, err := NormalizeReasoningEffort(effort)
	if err != nil {
		return err
	}
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()

	m.mu.RLock()
	name := m.activeLLMNameLocked()
	entry, ok := m.loadedEntries[name]
	typ := m.typeMap[name]
	bin := m.loadedBinaries[name]
	execDir := m.config.ExecDir
	handshake := m.config.Handshake
	coreLogger := m.coreLogger
	m.mu.RUnlock()
	if name == "" || !ok || typ != "llm" {
		return errors.New("没有可用的 LLM 插件")
	}
	if bin == "" {
		bin = entry.BinaryPath
	}
	prev := entry.Env[ReasoningEffortEnvKey]
	if prev == normalized {
		return nil // 已是目标档位：无需重载
	}
	if err := m.persistReasoningEffort(name, normalized); err != nil {
		return err
	}
	if err := m.hotReloadLLM(name, bin, execDir, handshake, coreLogger, func(env map[string]string) {
		if normalized == "" {
			delete(env, ReasoningEffortEnvKey)
		} else {
			env[ReasoningEffortEnvKey] = normalized
		}
	}); err != nil {
		// 回滚配置文件，避免「配置写了新值但运行时仍是旧插件」的错位。
		_ = m.persistReasoningEffort(name, prev)
		return fmt.Errorf("切换思考强度失败: %w", err)
	}
	m.logger.Info("reasoning effort switched", "plugin", name, "from", prev, "to", normalized)
	return nil
}

// setPluginEnvScalar 在插件条目映射节点上设置/删除 env.<key>。
// value 为空串表示删除该键；返回是否发生了变更。
func setPluginEnvScalar(entry *yaml.Node, key, value string) bool {
	var envNode *yaml.Node
	for i := 0; i+1 < len(entry.Content); i += 2 {
		if entry.Content[i].Value == "env" && entry.Content[i+1].Kind == yaml.MappingNode {
			envNode = entry.Content[i+1]
			break
		}
	}
	if envNode == nil {
		if value == "" {
			return false
		}
		envNode = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		envNode.Content = append(envNode.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value})
		entry.Content = append(entry.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "env"}, envNode)
		return true
	}
	for i := 0; i+1 < len(envNode.Content); i += 2 {
		if envNode.Content[i].Value != key {
			continue
		}
		if value == "" {
			envNode.Content = append(envNode.Content[:i], envNode.Content[i+2:]...)
			return true
		}
		if envNode.Content[i+1].Value == value {
			return false
		}
		envNode.Content[i+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
		return true
	}
	if value == "" {
		return false
	}
	envNode.Content = append(envNode.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value})
	return true
}

// persistReasoningEffort 把思考强度写入 config.yaml 对应插件条目的 env
// （yaml.Node 级操作，保留注释与其余内容）；空串删除该键。
func (m *Manager) persistReasoningEffort(pluginName, effort string) error {
	path := m.persistConfigPath()
	doc, err := readConfigDocumentNode(path)
	if err != nil {
		return fmt.Errorf("思考强度: 读取配置失败: %w", err)
	}
	if doc == nil {
		return fmt.Errorf("思考强度: 配置文件不存在: %s", path)
	}
	root := configMappingNode(doc)
	seq := findPluginsSequence(root)
	if seq == nil {
		return fmt.Errorf("思考强度: 配置中没有 plugins 序列: %s", path)
	}
	for _, item := range seq.Content {
		if item.Kind != yaml.MappingNode || entryNameFromNode(item) != pluginName {
			continue
		}
		if !setPluginEnvScalar(item, ReasoningEffortEnvKey, effort) {
			return nil
		}
		if err := saveConfigNode(path, doc); err != nil {
			return fmt.Errorf("思考强度: 写回配置失败: %w", err)
		}
		return nil
	}
	return fmt.Errorf("思考强度: 配置中未找到插件条目 %s", pluginName)
}
