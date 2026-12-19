package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/yy003x/sn-code/internal/infrastructure/tools"
)

func TestToolLabelCannotInjectTerminalControl(t *testing.T) {
	for _, name := range []string{"read", "read\x1b[2J\x1b]52;c;Zm9v\x07"} {
		m := &model{view: viewport.New(80, 16), width: 80}
		m.line("工具 · "+name, "contents")
		if got, want := m.transcript.String(), "\n工具 · read\ncontents\n"; got != want {
			t.Fatalf("unexpected transcript: got %q, want %q", got, want)
		}
	}
}

func TestPermissionRequiresExplicitAnswer(t *testing.T) {
	m := &model{view: viewport.New(80, 16), width: 80, busy: true, events: make(chan tea.Msg)}
	reply := make(chan bool, 1)
	m.Update(permissionRequest{tools.Permission{Tool: "bash", Reason: "external effects"}, reply})
	select {
	case <-reply:
		t.Fatal("permission auto-approved")
	default:
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if <-reply {
		t.Fatal("denial approved")
	}
	if m.permission != nil {
		t.Fatal("permission request retained")
	}
}

func TestProviderOutputCannotInjectTerminalControl(t *testing.T) {
	input := "hello\x1b[2J\x1b]52;c;Zm9v\x07\rworld\n中文"
	got := safe(input)
	if strings.ContainsAny(got, "\x1b\x07\r") || !strings.Contains(got, "中文") {
		t.Fatalf("unsafe render %q", got)
	}
}
