package tools

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// 同目录替换避免写入失败截断原文件；提交前检查编辑基线，拒绝覆盖已观察到的并发修改。
// 这不是跨进程事务，调用方仍应避免同时编辑同一个文件。
func atomicWrite(ctx context.Context, path string, data, expected []byte, compare bool) error {
	mode := os.FileMode(0644)
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("write requires a regular file, not a symlink or special file: %s", path)
		}
		mode = info.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".sn-code-write-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err = f.Chmod(mode); err != nil {
		return err
	}
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	current, statErr := os.Lstat(path)
	if info == nil {
		if !os.IsNotExist(statErr) {
			return fmt.Errorf("file appeared during write; read it before retrying: %s", path)
		}
	} else if statErr != nil || !os.SameFile(info, current) || info.Size() != current.Size() || !info.ModTime().Equal(current.ModTime()) {
		return fmt.Errorf("file changed during write; read it before retrying: %s", path)
	}
	if compare {
		actual, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(actual, expected) {
			return fmt.Errorf("file changed during edit; read it before retrying: %s", path)
		}
	}
	return os.Rename(f.Name(), path)
}

type replacement struct {
	OldText string `json:"oldText"`
	NewText string `json:"newText"`
}

func applyEdits(original []byte, edits []replacement) ([]byte, string, error) {
	if bytes.IndexByte(original, 0) >= 0 {
		return nil, "", fmt.Errorf("cannot edit a binary file")
	}
	bom := ""
	content := string(original)
	if strings.HasPrefix(content, "\ufeff") {
		bom = "\ufeff"
		content = strings.TrimPrefix(content, bom)
	}
	crlf := strings.Count(content, "\r\n") > strings.Count(content, "\n")/2
	content = strings.ReplaceAll(content, "\r\n", "\n")
	type change struct {
		start, end int
		old, next  string
	}
	var changes []change
	for _, e := range edits {
		old := strings.ReplaceAll(e.OldText, "\r\n", "\n")
		if old == "" || strings.Count(content, old) != 1 {
			return nil, "", fmt.Errorf("oldText must match exactly once; read the file and include unique context")
		}
		start := strings.Index(content, old)
		changes = append(changes, change{start, start + len(old), old, strings.ReplaceAll(e.NewText, "\r\n", "\n")})
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].start < changes[j].start })
	var out, diff strings.Builder
	end := 0
	for _, c := range changes {
		if c.start < end {
			return nil, "", fmt.Errorf("edits overlap; each edit must target a separate range in the original file")
		}
		out.WriteString(content[end:c.start])
		out.WriteString(c.next)
		end = c.end
		fmt.Fprintf(&diff, "@@ line %d @@\n-%s\n+%s\n", 1+strings.Count(content[:c.start], "\n"), strings.ReplaceAll(c.old, "\n", "\n-"), strings.ReplaceAll(c.next, "\n", "\n+"))
	}
	out.WriteString(content[end:])
	next := out.String()
	if crlf {
		next = strings.ReplaceAll(next, "\n", "\r\n")
	}
	return []byte(bom + next), truncate(diff.String()), nil
}
