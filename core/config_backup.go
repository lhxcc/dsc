package core

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/go-hclog"
)

// 配置自愈：config.yaml 与 preset <mode>.yaml 都是会被改写的配置文件。
// 每次成功启动后，把已生效的 config.yaml 与当前 mode 的 preset 各自独立备份到
// config-backups/（旋转保留最近 N 份，互为独立、互不串扰）。当某份文件「无法解析」
// （坏 YAML 等配置损坏）时，宿主「分别还原」该文件自己的最近正常备份再继续启动——
// 不做跨文件合并式恢复，避免 A 坏了却用 B 的备份去套。
//
// 注意边界：插件启动失败（二进制缺失、插件自身 panic 等）不属于配置损坏。
// 配置能解析就说明用户写的是有效配置，绝不能因此把整份配置替换成旧备份——
// 那会静默丢掉用户最近的修改（桌面端切换项目时尤其明显）。

// backupKeep 旋转保留的最近正常配置份数。
const backupKeep = 10

// backupConfigDir / backupPresetDir：config.yaml 与 preset 各自独立的备份子目录名。
const (
	backupConfigDir = "config-backups"
	backupPresetDir = "preset-backups"
)

// backupDir 返回某配置文件所在目录下的备份目录：config.yaml 用 config-backups/，
// preset（standard/minimal/... 等模式文件）用 preset-backups/，两者独立、互不串扰。
func backupDir(file string) string {
	base := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	sub := backupConfigDir
	if base != "config" {
		sub = backupPresetDir
	}
	return PJoin(PDir(file), sub)
}

// backupName 由源文件名.prefix 派生备份文件名：<base>.<ts>.yaml。
// 不同来源文件用各自 base（如 config、standard）作前缀，互不覆盖、各自旋转。
func backupName(file string) string {
	base := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	ts := time.Now().Format("20060102-150405.000")
	return fmt.Sprintf("%s.%s.yaml", base, ts)
}

// BackupGoodFile 把一份已生效的配置文件（config.yaml 或 preset）备份进备份目录，
// 并修剪到最近 N 份（按各自文件名前缀区分、独立旋转）。返回备份路径。
func BackupGoodFile(file string, logger hclog.Logger) (string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("backup good file: read %s: %w", file, err)
	}
	dir := backupDir(file)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", fmt.Errorf("backup good file: mkdir %s: %w", dir, err)
	}
	path := PJoin(dir, backupName(file))
	if err := os.WriteFile(path, data, 0644); err != nil {
		return "", fmt.Errorf("backup good file: write %s: %w", path, err)
	}
	trimBackups(dir, backupPrefix(file))
	return path, nil
}

// backupPrefix 返回本文件备份文件名的公共前缀（<base>.），用于区分不同来源的备份。
func backupPrefix(file string) string {
	return strings.TrimSuffix(filepath.Base(file), filepath.Ext(file)) + "."
}

// trimBackups 修剪备份目录，仅保留某前缀下最近 N 份（文件名按时间排倒序）。
func trimBackups(dir, prefix string) {
	entries, _ := os.ReadDir(dir)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), prefix) && strings.HasSuffix(e.Name(), ".yaml") {
			names = append(names, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	for i := backupKeep; i < len(names); i++ {
		_ = os.Remove(PJoin(dir, names[i]))
	}
}

// LatestGoodBackup 返回某文件在备份目录中最近一份正常备份路径；无则返回空串。
func LatestGoodBackup(file string) (string, error) {
	entries, err := os.ReadDir(backupDir(file))
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	prefix := backupPrefix(file)
	best := ""
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), prefix) || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		if e.Name() > best {
			best = e.Name()
		}
	}
	if best == "" {
		return "", nil
	}
	return PJoin(backupDir(file), best), nil
}

// RestoreGoodFile 用一份备份覆盖源文件（保证启动可回读正常版本）。
func RestoreGoodFile(file, backup string, logger hclog.Logger) error {
	data, err := os.ReadFile(backup)
	if err != nil {
		return fmt.Errorf("restore file: read backup %s: %w", backup, err)
	}
	if err := os.MkdirAll(PDir(file), 0755); err != nil {
		return err
	}
	if err := os.WriteFile(file, data, 0644); err != nil {
		return fmt.Errorf("restore file: write %s: %w", file, err)
	}
	if logger != nil {
		logger.Info("restored file from good backup", "file", file, "backup", backup)
	}
	return nil
}

// HealConfigFile 在配置文件「无法解析」时做一次自愈：先把当前坏版留档，再还原
// 最近正常备份，返回还原所用的备份路径（没有可用备份时返回空串）。
//
// 只在配置解析失败时调用。插件启动失败不是配置损坏，不能走这里——那会把用户
// 最近改好的有效配置替换成旧备份，静默丢掉修改（桌面端在项目切换时触发过一次）。
func HealConfigFile(file string, logger hclog.Logger) (string, error) {
	latest, err := LatestGoodBackup(file)
	if err != nil {
		return "", err
	}
	if latest == "" {
		return "", nil
	}
	if bad, berr := BackupGoodFile(file, logger); berr == nil {
		if logger != nil {
			logger.Warn("config file is unparsable, bad copy kept before restore", "bad", bad)
		}
	}
	if err := RestoreGoodFile(file, latest, logger); err != nil {
		return "", err
	}
	return latest, nil
}
