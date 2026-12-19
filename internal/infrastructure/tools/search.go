package tools

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
)

// Git 自己解释嵌套 .gitignore、全局 excludes 和取反规则，避免维护近似解析器。
// 非 Git 目录仍可搜索；.ignore 不是 Git 规则，当前不作兼容承诺。
func repository(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		path = filepath.Dir(path)
	}
	for {
		if _, err := os.Stat(filepath.Join(path, ".git")); err == nil {
			return path, nil
		} else if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(path)
		if parent == path {
			return "", nil
		}
		path = parent
	}
}

func ignoredChildren(ctx context.Context, repo, dir string) (map[string]bool, error) {
	ignored := map[string]bool{}
	if repo == "" {
		return ignored, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return ignored, nil
	}
	var input bytes.Buffer
	for _, entry := range entries {
		input.WriteString(filepath.Join(dir, entry.Name()))
		input.WriteByte(0)
	}
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "check-ignore", "--no-index", "--stdin", "-z")
	cmd.Stdin = &input
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
			return nil, fmt.Errorf("Git ignore check failed (git is required inside repositories): %w: %s", err, stderr.String())
		}
	}
	for _, path := range bytes.Split(out, []byte{0}) {
		if len(path) > 0 {
			ignored[string(path)] = true
		}
	}
	return ignored, nil
}

func walk(ctx context.Context, root string, visit func(string, fs.DirEntry) error) error {
	repo, err := repository(root)
	if err != nil {
		return err
	}
	ignored := map[string]bool{}
	return filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if path != root && (ignored[path] || e.Name() == ".git" || (e.IsDir() && e.Name() == "node_modules")) {
			if e.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if e.IsDir() {
			children, err := ignoredChildren(ctx, repo, path)
			if err != nil {
				return err
			}
			for path := range children {
				ignored[path] = true
			}
		}
		return visit(path, e)
	})
}
