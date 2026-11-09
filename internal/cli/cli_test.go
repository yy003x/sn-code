package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStandaloneManagementAndCredentialFailure(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HYCODE_CODING_AGENT_DIR", filepath.Join(home, "agent"))
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	stdin, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	for _, args := range [][]string{{"--version"}, {"--help"}, {"--list-models", "gpt-4.1"}} {
		var out, errout bytes.Buffer
		if err := Run(context.Background(), args, stdin, &out, &errout); err != nil {
			t.Fatal(err)
		}
		if out.Len() == 0 {
			t.Fatal("no management output")
		}
	}
	var out, errout bytes.Buffer
	err = Run(context.Background(), []string{"--print", "--no-extensions", "--no-mcp", "--no-skills", "--no-session", "--model", "openai/gpt-4.1", "hello"}, stdin, &out, &errout)
	if err == nil || !strings.Contains(err.Error(), "API key") {
		t.Fatalf("expected credential error: %v", err)
	}
	for _, name := range []string{".sn", ".pi", "agent"} {
		if _, err = os.Stat(filepath.Join(home, name)); !os.IsNotExist(err) {
			t.Fatalf("unexpected directory %s", name)
		}
	}
}

func TestInterspersedFlagsAndRejectedModes(t *testing.T) {
	o, err := parse([]string{"explain", "--model=x/y", "--print", "this"})
	if err != nil || o.model != "x/y" || strings.Join(o.prompts, " ") != "explain this" {
		t.Fatalf("parse %+v %v", o, err)
	}
	if _, err = parse([]string{"--mode", "rpc"}); err == nil {
		t.Fatal("unimplemented protocol accepted")
	}
	if _, err = parse([]string{"--resume", "x", "--no-session"}); err == nil {
		t.Fatal("contradictory persistence accepted")
	}
}
