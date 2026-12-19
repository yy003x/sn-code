package session

import (
	"bytes"
	"os"
	"testing"

	"github.com/yy003x/sn-code/internal/infrastructure/ai"
)

func TestDamagedSessionIsIsolatedAndRepairBacksUpOriginal(t *testing.T) {
	dir := t.TempDir()
	good := New(dir, dir, true)
	if err := good.AddMessage(ai.Text("user", "healthy")); err != nil {
		t.Fatal(err)
	}
	good.Close()
	bad := New(dir, dir, true)
	if err := bad.AddMessage(ai.Text("user", "preserve")); err != nil {
		t.Fatal(err)
	}
	bad.Close()
	b, _ := os.ReadFile(bad.Path)
	damaged := append(bytes.Clone(b), []byte(`{"type":"message"`)...)
	if err := os.WriteFile(bad.Path, damaged, 0600); err != nil {
		t.Fatal(err)
	}
	scan, err := Scan(dir, dir)
	if err != nil || len(scan.Sessions) != 1 || len(scan.Issues) != 1 {
		t.Fatalf("%+v %v", scan, err)
	}
	preview, err := Repair(bad.Path, false)
	if err != nil || preview.Applied || preview.DroppedBytes == 0 {
		t.Fatalf("%+v %v", preview, err)
	}
	actual, _ := os.ReadFile(bad.Path)
	if !bytes.Equal(actual, damaged) {
		t.Fatal("preview modified session")
	}
	r, err := Repair(bad.Path, true)
	if err != nil || !r.Applied {
		t.Fatalf("%+v %v", r, err)
	}
	backup, _ := os.ReadFile(r.Backup)
	if !bytes.Equal(backup, damaged) {
		t.Fatal("backup lost data")
	}
	s, err := Resume(bad.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.Messages()[0].Text() != "preserve" {
		t.Fatal("valid history lost")
	}
	if _, err := Repair(bad.Path, true); err == nil {
		t.Fatal("repair accepted open session")
	}
}

func TestRepairPreservesValidUnterminatedRecord(t *testing.T) {
	dir := t.TempDir()
	s := New(dir, dir, true)
	if err := s.AddMessage(ai.Text("user", "last message")); err != nil {
		t.Fatal(err)
	}
	s.Close()
	b, _ := os.ReadFile(s.Path)
	if err := os.WriteFile(s.Path, b[:len(b)-1], 0600); err != nil {
		t.Fatal(err)
	}
	r, err := Repair(s.Path, true)
	if err != nil || r.Action != "append_newline" || r.DroppedBytes != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	actual, _ := os.ReadFile(s.Path)
	if !bytes.Equal(actual, b) {
		t.Fatal("last valid record discarded")
	}
}
