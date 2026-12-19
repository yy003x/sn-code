package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/yy003x/sn-code/internal/infrastructure/config"
	"github.com/yy003x/sn-code/internal/infrastructure/session"
)

func TestFindPrefersExactNameOverPrefix(t *testing.T) {
	dir, cwd := t.TempDir(), t.TempDir()
	c := &config.Config{Dir: dir, CWD: cwd}
	named := map[string]string{}
	for _, name := range []string{"api", "api-v2"} {
		s := session.New(dir, cwd, true)
		if err := s.Append(session.Entry{Type: "session_info", Name: name}); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		named[name] = s.Path
	}
	if path, _, err := Find(c, "api"); err != nil || path != named["api"] {
		t.Fatalf("exact name: %q %v", path, err)
	}
	if path, _, err := Find(c, "api-v"); err != nil || path != named["api-v2"] {
		t.Fatalf("unique prefix: %q %v", path, err)
	}
	if _, _, err := Find(c, "ap"); err == nil {
		t.Fatal("ambiguous prefix accepted")
	}
}

func TestResumeRestoresThinkingThroughSymlinkedDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SN_CODE_AGENT_DIR", home)
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	// 模拟编辑器经 ACP 写入解析后的真实路径，再从终端的链接路径恢复。
	original, err := config.Load(real)
	if err != nil {
		t.Fatal(err)
	}
	store := session.New(original.Dir, real, true)
	if err = store.Append(session.Entry{Type: "thinking_level_change", Thinking: "high"}); err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(link)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := Open(c, Options{Path: store.Path, NoSkills: true})
	if err != nil {
		t.Fatal(err)
	}
	if opened.Thinking != "high" {
		t.Fatalf("open thinking: %q", opened.Thinking)
	}
	if err = opened.Store.Close(); err != nil {
		t.Fatal(err)
	}
	fresh, err := Open(c, Options{NoSkills: true})
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Store.Close()
	if err = fresh.Resume(store.Path); err != nil {
		t.Fatal(err)
	}
	if fresh.Thinking != "high" {
		t.Fatalf("resume thinking: %q", fresh.Thinking)
	}
}
