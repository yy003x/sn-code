package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yy003x/sn-code/internal/infrastructure/ai"
)

func TestStandaloneManagementAndCredentialFailure(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SN_CODE_AGENT_DIR", filepath.Join(home, "agent"))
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

func TestJSONStartupFailureHasOneTerminalResult(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SN_CODE_AGENT_DIR", filepath.Join(home, "agent"))
	stdin, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	var out, stderr bytes.Buffer
	err = Run(context.Background(), []string{"--mode", "json", "--permissions", "invalid", "task"}, stdin, &out, &stderr)
	if err == nil {
		t.Fatal("invalid mode accepted")
	}
	var e ai.Event
	if err = json.Unmarshal(out.Bytes(), &e); err != nil || e.Type != "result" || e.Result.Status != "failed" || e.Result.Error.Phase != "startup" {
		t.Fatalf("%s %v", out.String(), err)
	}
}

func TestDoctorIsOfflineAndDoesNotCreateUserDirectories(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SN_CODE_AGENT_DIR", filepath.Join(home, "absent"))
	t.Setenv("OPENAI_API_KEY", "")
	var out bytes.Buffer
	err := doctor([]string{"--json", "--cwd", home, "--model", "openai/gpt-4.1"}, &out)
	if err == nil || !json.Valid(out.Bytes()) || !strings.Contains(out.String(), "credentials") {
		t.Fatalf("%s %v", out.String(), err)
	}
	if _, err := os.Stat(filepath.Join(home, "absent")); !os.IsNotExist(err) {
		t.Fatal("doctor wrote user directory")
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
	// 旧的 sn-code call 写法不能落入 Agent 提示词。
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SN_CODE_AGENT_DIR", t.TempDir())
	var out, stderr strings.Builder
	err = Run(context.Background(), []string{"call", "--model", "x/y", "hi"}, nil, &out, &stderr)
	if err == nil || !strings.Contains(err.Error(), "sn-llm") || out.Len() != 0 {
		t.Fatalf("call guard: %v %q", err, out.String())
	}
}
