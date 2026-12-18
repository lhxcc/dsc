package main

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"dsc/core"
)

// 数据目录相关常量与落点：
//
//	runtimeDir：随包只读（plugins/skills/config 模板）
//	dataDir   ：用户可写（config、sessions、memory、attachments、temp、cron、projects）
//
// 桌面端首次启动把旧 bundle 内的用户数据迁到 dataDir；DSC_HOME 场景进入 legacy
// 布局（dataDir == runtimeDir），不迁移、复用原目录，避免搬走 TUI 正在用的会话。
const (
	dataDirEnvName    = "DSC_DATA_DIR"
	migratedMarker    = ".migrated-from-bundle"
	legacyStagingName = ".migrating"
)

// resolveDataDir 解析可写数据根。第二个返回值表示 legacy 布局（dataDir 与 runtimeDir
// 相同）：此时不迁移，默认项目复用根下原目录。
func resolveDataDir(runtimeDir string) (string, bool, error) {
	if v := strings.TrimSpace(os.Getenv(dataDirEnvName)); v != "" {
		abs, err := core.PAbs(v)
		if err != nil {
			return "", false, fmt.Errorf("DSC_DATA_DIR: %w", err)
		}
		abs = core.PClean(abs)
		if err := os.MkdirAll(abs, 0o755); err != nil {
			return "", false, fmt.Errorf("创建 DSC_DATA_DIR %s: %w", abs, err)
		}
		return abs, core.PClean(abs) == core.PClean(runtimeDir), nil
	}
	// DSC_HOME 是开发/TUI 共用的运行目录：沿用原目录并进入 legacy 布局，绝不迁移。
	if v := strings.TrimSpace(os.Getenv("DSC_HOME")); v != "" {
		abs, err := core.PAbs(v)
		if err != nil {
			return "", false, fmt.Errorf("DSC_HOME: %w", err)
		}
		abs = core.PClean(abs)
		if err := os.MkdirAll(abs, 0o755); err != nil {
			return "", false, fmt.Errorf("创建 DSC_HOME %s: %w", abs, err)
		}
		return abs, true, nil
	}

	var base string
	switch runtime.GOOS {
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false, fmt.Errorf("定位用户主目录: %w", err)
		}
		base = core.PJoin(home, "Library", "Application Support", "DSC-Desktop")
	case "windows":
		root := strings.TrimSpace(os.Getenv("APPDATA"))
		if root == "" {
			root = strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
		}
		if root == "" {
			return "", false, fmt.Errorf("APPDATA/LOCALAPPDATA 均未设置，无法定位数据目录")
		}
		base = core.PJoin(root, "DSC-Desktop")
	default:
		if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
			base = core.PJoin(xdg, "dsc-desktop")
		} else {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", false, fmt.Errorf("定位用户主目录: %w", err)
			}
			base = core.PJoin(home, ".local", "share", "dsc-desktop")
		}
	}
	base = core.PClean(base)
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", false, fmt.Errorf("创建数据目录 %s: %w", base, err)
	}
	return base, core.PClean(base) == core.PClean(runtimeDir), nil
}

// migrated 判断跨根迁移是否已完成（唯一完成依据）。
func migrated(dataDir string) bool {
	_, err := os.Stat(core.PJoin(dataDir, migratedMarker))
	return err == nil
}

// migrateLegacyData 把旧 bundle 内的用户数据迁到 dataDir。
//
// 仅在跨根场景调用；legacy 布局（dataDir == runtimeDir）必须由调用方跳过。
// 顺序：先复制到 <dataDir>/.migrating 暂存 → 全部成功后逐文件落位 → 最后写标记。
// 幂等以 marker 为准：config.yaml 已由首次启动生成并不代表迁移完成，必须补迁
// sessions/memory 等；目标已存在的文件一律保留（不覆盖用户改动）。
func migrateLegacyData(runtimeDir, dataDir, defaultProjectID string) error {
	runtimeDir = core.PClean(runtimeDir)
	dataDir = core.PClean(dataDir)
	if runtimeDir == "" || dataDir == "" || runtimeDir == dataDir {
		return nil
	}
	if migrated(dataDir) {
		return nil
	}
	staging := core.PJoin(dataDir, legacyStagingName)
	if err := os.RemoveAll(staging); err != nil {
		return fmt.Errorf("清理迁移暂存目录: %w", err)
	}
	if err := os.MkdirAll(staging, 0o755); err != nil {
		return fmt.Errorf("创建迁移暂存目录: %w", err)
	}

	projectStaging := core.PJoin(staging, "projects", defaultProjectID)
	copies := []struct{ src, dst string }{
		{core.PJoin(runtimeDir, "config"), core.PJoin(staging, "config")},
		{core.PJoin(runtimeDir, "sessions"), core.PJoin(projectStaging, "sessions")},
		{core.PJoin(runtimeDir, core.MemoryDirName), core.PJoin(projectStaging, "memory")},
		{core.PJoin(runtimeDir, "attachments"), core.PJoin(projectStaging, "attachments")},
		{core.PJoin(runtimeDir, "cron"), core.PJoin(projectStaging, "cron")},
	}
	for _, c := range copies {
		if _, err := os.Stat(c.src); err != nil {
			if os.IsNotExist(err) {
				continue // 来源缺失：全新安装或该目录未使用
			}
			return fmt.Errorf("检查迁移来源 %s: %w", c.src, err)
		}
		if err := copyTreePreserveMode(c.src, c.dst); err != nil {
			return fmt.Errorf("迁移 %s → %s: %w", c.src, c.dst, err)
		}
	}
	if err := moveTree(staging, dataDir); err != nil {
		return fmt.Errorf("迁移落位失败: %w", err)
	}
	if err := os.RemoveAll(staging); err != nil {
		return fmt.Errorf("清理迁移暂存目录: %w", err)
	}
	marker := core.PJoin(dataDir, migratedMarker)
	content := fmt.Sprintf("source=%s\ntime=%s\n", runtimeDir, time.Now().Format(time.RFC3339))
	if err := os.WriteFile(marker, []byte(content), 0o644); err != nil {
		return fmt.Errorf("写入迁移标记: %w", err)
	}
	return nil
}
