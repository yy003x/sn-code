package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/viewport"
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

func TestProviderOutputCannotInjectTerminalControl(t *testing.T) {
	input := "hello\x1b[2J\x1b]52;c;Zm9v\x07\rworld\n中文"
	got := safe(input)
	if strings.ContainsAny(got, "\x1b\x07\r") || !strings.Contains(got, "中文") {
		t.Fatalf("unsafe render %q", got)
	}
}
