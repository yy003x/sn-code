package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAtomicEditPreservesOriginalOnFailureAndModeOnSuccess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	original := []byte("\ufefffirst\r\nsecond\r\n")
	if err := os.WriteFile(path, original, 0750); err != nil {
		t.Fatal(err)
	}
	next, diff, err := applyEdits(original, []replacement{{"first", "一"}, {"second", "二"}})
	if err != nil || string(next) != "\ufeff一\r\n二\r\n" || !strings.Contains(diff, "+二") {
		t.Fatalf("%q %s %v", next, diff, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := atomicWrite(ctx, path, next, original, true); err == nil {
		t.Fatal("cancelled write succeeded")
	}
	if err := atomicWrite(context.Background(), path, next, []byte("stale"), true); err == nil {
		t.Fatal("stale edit succeeded")
	}
	b, _ := os.ReadFile(path)
	if string(b) != string(original) {
		t.Fatal("failed write changed original")
	}
	if err := atomicWrite(context.Background(), path, next, original, true); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0750 {
		t.Fatal("mode changed")
	}
	if _, _, err := applyEdits([]byte("abcdef"), []replacement{{"abc", "x"}, {"bc", "y"}}); err == nil {
		t.Fatal("overlapping edits accepted")
	}
	stages, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".sn-code-write-*"))
	if len(stages) != 0 {
		t.Fatal("temporary files leaked")
	}
}

func TestPermissionModesAndSymlinkEscape(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	r, err := New(root, filepath.Join(root, "output"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(outside, "bad"), "escape/bad"} {
		if m := invoke(r, "write", map[string]any{"path": path, "content": "bad"}); !m.IsError {
			t.Fatal("outside write allowed")
		}
	}
	if m := invoke(r, "bash", map[string]any{"command": "touch bad"}); !m.IsError {
		t.Fatal("shell allowed without authorization")
	}
	r.Mode = "read-only"
	if m := invoke(r, "write", map[string]any{"path": "bad", "content": "bad"}); !m.IsError {
		t.Fatal("read-only write allowed")
	}
	r.Mode = "workspace"
	if m := invoke(r, "write", map[string]any{"path": "good", "content": "ok"}); m.IsError {
		t.Fatal(m.Text())
	}
	if _, err := os.Stat(filepath.Join(outside, "bad")); !os.IsNotExist(err) {
		t.Fatal("permission failure wrote a file")
	}
}

func TestSearchUsesGitIgnoreIncludingNestedNegation(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("%s %v", out, err)
	}
	for path, value := range map[string]string{".gitignore": "*.tmp\n!keep.tmp\n", "keep.tmp": "needle", "skip.tmp": "needle", "sub/.gitignore": "hidden.txt\n", "sub/hidden.txt": "needle", "sub/visible.txt": "needle"} {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(value), 0644); err != nil {
			t.Fatal(err)
		}
	}
	r, err := New(root, filepath.Join(root, "out"))
	if err != nil {
		t.Fatal(err)
	}
	m := invoke(r, "grep", map[string]any{"pattern": "needle"})
	if m.IsError || !strings.Contains(m.Text(), "keep.tmp") || !strings.Contains(m.Text(), "visible.txt") || strings.Contains(m.Text(), "skip.tmp") || strings.Contains(m.Text(), "hidden.txt") {
		t.Fatal(m.Text())
	}
}
