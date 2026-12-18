package main

import (
	"io"
	"os"

	"dsc/core"
)

// copyTreePreserveMode 递归复制目录树，保留来源权限位（插件二进制依赖执行位）。
// 目标已存在的文件一律跳过：迁移重试与用户已有数据都以先到者为准，不做覆盖。
func copyTreePreserveMode(src, dst string) error {
	return core.PWalk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := core.PRel(src, path)
		if rerr != nil {
			return rerr
		}
		target := core.PJoin(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm()|0o700)
		}
		if _, serr := os.Stat(target); serr == nil {
			return nil // 已存在：跳过，不覆盖
		}
		return copyFilePreserveMode(path, target, info.Mode().Perm())
	})
}

// copyFilePreserveMode 复制单文件并保留权限位；目标目录不存在时自动创建。
func copyFilePreserveMode(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(core.PDir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		if os.IsExist(err) {
			return nil // 并发/重试下的重复复制：按已存在处理
		}
		return err
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}

// moveTree 把 src 下的文件移动到 dst（同名已存在则跳过）。用于迁移暂存目录落位：
// 暂存与目标同卷，rename 原子且不会留下半写文件。
func moveTree(src, dst string) error {
	return core.PWalk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := core.PRel(src, path)
		if rerr != nil {
			return rerr
		}
		target := core.PJoin(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm()|0o700)
		}
		if _, serr := os.Stat(target); serr == nil {
			return nil // 目标已有同文件：保留目标
		}
		if err := os.MkdirAll(core.PDir(target), 0o755); err != nil {
			return err
		}
		if rerr := os.Rename(path, target); rerr == nil {
			return nil
		}
		// 跨设备等 rename 失败场景回退为复制。
		return copyFilePreserveMode(path, target, info.Mode().Perm())
	})
}
