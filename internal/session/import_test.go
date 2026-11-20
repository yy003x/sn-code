package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yy003x/sn-code/internal/config"
)

func TestImportRuntimePreservesHistoryAndIdentity(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	t.Setenv("SN_CODE_AGENT_DIR", home)
	cfg, err := config.Load(cwd)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Settings.Profiles = map[string]string{"api-test": "openai/gpt-4.1"}
	header, err := json.Marshal(Header{Type: "session", Version: 3, ID: "old-id", CWD: cwd})
	if err != nil {
		t.Fatal(err)
	}
	original := string(header) + "\n" + strings.Join([]string{
		`{"type":"model_change","id":"1","parentId":"","modelChange":{"profile":"api-test"}}`,
		`{"type":"message","id":"2","parentId":"1","message":{"role":"assistant","tool_calls":[{"id":"call1","name":"read","arguments":{"path":"one"}}]}}`,
		`{"type":"message","id":"3","parentId":"2","message":{"role":"tool","tool_call_id":"call1","content":"payload"}}`,
		`{"type":"session_info","id":"4","parentId":"3","sessionInfo":{"name":"history"}}`, ""}, "\n")
	source := filepath.Join(t.TempDir(), "original.jsonl")
	if err = os.WriteFile(source, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	dest, err := ImportRuntime(home, source, cfg.Select)
	if err != nil {
		t.Fatal(err)
	}
	got, err := read(dest)
	if err != nil {
		t.Fatal(err)
	}
	m := got.Messages()
	if got.Header.ID != "old-id" || got.Name() != "history" || got.Model() != "openai/gpt-4.1" || len(m) != 2 || len(m[0].Calls()) != 1 || m[1].ToolCallID != "call1" || m[1].ToolName != "read" || m[1].Text() != "payload" {
		t.Fatalf("lost imported session data: %+v", got)
	}
	if _, err = ImportRuntime(home, source, cfg.Select); err == nil {
		t.Fatal("duplicate import replaced a session")
	}
	b, err := os.ReadFile(source)
	if err != nil || string(b) != original {
		t.Fatal("source session changed")
	}
}
