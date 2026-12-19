package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yy003x/sn-code/internal/infrastructure/ai"
)

func invoke(r *Registry, name string, args any) ai.Message {
	b, _ := json.Marshal(args)
	return r.Run(context.Background(), ai.Block{ID: "call", Name: name, Arguments: b})
}

func TestFileToolsAndSchemaValidation(t *testing.T) {
	dir := t.TempDir()
	r, err := New(dir, filepath.Join(dir, "output"))
	if err != nil {
		t.Fatal(err)
	}
	if m := invoke(r, "write", map[string]any{"path": "sub/a.txt", "content": "alpha\n中文\nomega\n"}); m.IsError {
		t.Fatal(m.Text())
	}
	if m := invoke(r, "read", map[string]any{"path": "sub/a.txt", "offset": 2, "limit": 1}); m.IsError || !strings.HasPrefix(m.Text(), "中文\n") || !strings.Contains(m.Text(), "offset=3") {
		t.Fatal(m.Text())
	}
	if m := invoke(r, "edit", map[string]any{"path": "sub/a.txt", "oldText": "中文", "newText": "完成"}); m.IsError {
		t.Fatal(m.Text())
	}
	b, err := os.ReadFile(filepath.Join(dir, "sub/a.txt"))
	if err != nil || string(b) != "alpha\n完成\nomega\n" {
		t.Fatalf("actual file: %q %v", b, err)
	}
	if m := invoke(r, "edit", map[string]any{"path": "sub/a.txt", "oldText": "a", "newText": "x"}); !m.IsError {
		t.Fatal("ambiguous edit succeeded")
	}
	if m := invoke(r, "write", map[string]any{"path": "bad.txt"}); !m.IsError {
		t.Fatal("missing content accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "bad.txt")); !os.IsNotExist(err) {
		t.Fatal("invalid arguments caused a write")
	}
	if m := invoke(r, "grep", map[string]any{"pattern": "完成", "path": "."}); m.IsError || !strings.Contains(m.Text(), "sub/a.txt:2:完成") {
		t.Fatal(m.Text())
	}
	if m := invoke(r, "find", map[string]any{"pattern": "**/*.txt"}); m.IsError || !strings.Contains(m.Text(), "sub/a.txt") {
		t.Fatal(m.Text())
	}
}

func TestBashCancellationStopsDescendantsAndKeepsOutput(t *testing.T) {
	dir := t.TempDir()
	r, err := New(dir, filepath.Join(dir, "output"))
	if err != nil {
		t.Fatal(err)
	}
	r.Mode = "trusted"
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	args, _ := json.Marshal(map[string]any{"command": "(sleep 1; printf bad > escaped.txt) & wait"})
	m := r.Run(ctx, ai.Block{ID: "c", Name: "bash", Arguments: args})
	if !m.IsError {
		t.Fatal("cancelled process succeeded")
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "escaped.txt")); !os.IsNotExist(err) {
		t.Fatal("descendant survived cancellation")
	}
	m = invoke(r, "bash", map[string]any{"command": "head -c 60000 /dev/zero | tr '\\0' x"})
	if m.IsError || !strings.Contains(m.Text(), "full output:") {
		t.Fatal(m.Text())
	}
	files, err := filepath.Glob(filepath.Join(dir, "output", "bash-*.log"))
	if err != nil || len(files) != 1 {
		t.Fatalf("output files %v %v", files, err)
	}
	info, err := os.Stat(files[0])
	if err != nil || info.Size() != 60000 || info.Mode().Perm() != 0600 {
		t.Fatalf("output size/permissions: %v %v", info, err)
	}
}
