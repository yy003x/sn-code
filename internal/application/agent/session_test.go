package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yy003x/sn-code/internal/infrastructure/ai"
	"github.com/yy003x/sn-code/internal/infrastructure/config"
	"github.com/yy003x/sn-code/internal/infrastructure/session"
)

func TestInterruptedToolIsNeverReplayed(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	store := session.New(dir, dir, true)
	defer store.Close()
	args, _ := json.Marshal(map[string]string{"path": "must-not-exist", "content": "danger"})
	message := ai.Message{Role: "assistant", Content: []ai.Block{{Type: "toolCall", ID: "unfinished", Name: "write", Arguments: args}}}
	if err := store.AddMessage(message); err != nil {
		t.Fatal(err)
	}
	s, err := New(&config.Config{Dir: dir, CWD: dir}, ai.Model{}, store, true)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.reconcile(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(dir, "must-not-exist")); !os.IsNotExist(err) {
		t.Fatal("tool was replayed")
	}
	context := store.Messages()
	if len(context) != 2 || context[1].ToolCallID != "unfinished" || !context[1].IsError || !strings.Contains(context[1].Text(), "may have had effects") {
		t.Fatalf("missing interrupted result: %+v", context)
	}
	if err = s.reconcile(); err != nil {
		t.Fatal(err)
	}
	if len(store.Messages()) != 2 {
		t.Fatal("recovery was not idempotent")
	}
}
