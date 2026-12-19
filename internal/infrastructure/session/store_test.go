package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/yy003x/sn-code/internal/infrastructure/ai"
)

func TestPersistenceBranchCompactionAndExclusiveResume(t *testing.T) {
	dir := t.TempDir()
	s := New(dir, dir, true)
	if err := s.AddMessage(ai.Text("user", "original goal")); err != nil {
		t.Fatal(err)
	}
	root := s.Leaf
	if err := s.AddMessage(ai.Text("assistant", "old answer")); err != nil {
		t.Fatal(err)
	}
	if err := s.AddMessage(ai.Text("user", "keep this task")); err != nil {
		t.Fatal(err)
	}
	first := s.Leaf
	if err := s.Append(Entry{Type: "compaction", Summary: "original goal and completed work", FirstKeptEntryID: first}); err != nil {
		t.Fatal(err)
	}
	messages := s.Messages()
	if len(messages) != 2 || messages[1].Text() != "keep this task" {
		t.Fatalf("compaction context: %+v", messages)
	}
	if other, err := Resume(s.Path); err == nil {
		other.Close()
		t.Fatal("concurrent writer accepted")
	}
	path := s.Path
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Resume(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Branch(root); err != nil {
		t.Fatal(err)
	}
	if err = s.AddMessage(ai.Text("assistant", "new branch")); err != nil {
		t.Fatal(err)
	}
	messages = s.Messages()
	if len(messages) != 2 || messages[0].Text() != "original goal" || messages[1].Text() != "new branch" {
		t.Fatalf("branch: %+v", messages)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("permissions: %v %v", info, err)
	}
}

func TestRejectIncompleteOrUnqualifiedModelSession(t *testing.T) {
	dir := t.TempDir()
	for _, tail := range []string{
		`{"type":"message","id":"a","parentId":null,"message":`,
		"{\"type\":\"model_change\",\"id\":\"a\",\"parentId\":null,\"modelChange\":{\"profile\":\"api-cc\"}}\n",
	} {
		path := filepath.Join(dir, ID()+".jsonl")
		header := "{\"type\":\"session\",\"version\":3,\"id\":\"x\",\"cwd\":\"/tmp\"}\n"
		if err := os.WriteFile(path, []byte(header+tail), 0600); err != nil {
			t.Fatal(err)
		}
		if s, err := Resume(path); err == nil {
			s.Close()
			t.Fatal("invalid session accepted")
		}
	}
}

func TestMemorySessionDoesNotCreateDirectories(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "absent")
	s := New(dir, "/tmp", false)
	if err := s.AddMessage(ai.Text("user", "hello")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("memory session wrote files")
	}
}
