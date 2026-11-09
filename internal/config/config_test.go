package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCustomProvidersAndIndependentDirectories(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HYCODE_CODING_AGENT_DIR", "")
	dir := filepath.Join(home, ".hycode", "agent")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "models.json"), []byte(`{"providers":{"api-cc":{"api":"anthropic-messages","baseUrl":"https://example.test","apiKey":"${HYCODE_TEST_KEY}","models":[{"id":"qwen","name":"Qwen","contextWindow":100000,"maxTokens":8192}]},"openai-codex":{"baseUrl":"https://gateway.test/backend-api"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"defaultProvider":"api-cc","defaultModel":"qwen","preserveUnknown":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(home)
	if err != nil {
		t.Fatal(err)
	}
	m, err := c.Select("")
	if err != nil || m.Selector() != "api-cc/qwen" {
		t.Fatalf("selection: %+v %v", m, err)
	}
	codex, err := c.Select("openai-codex/gpt-5.6-sol")
	if err != nil || codex.BaseURL != "https://gateway.test/backend-api" {
		t.Fatalf("override: %+v %v", codex, err)
	}
	if err = c.SaveModel(codex); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil || !strings.Contains(string(b), "preserveUnknown") {
		t.Fatal("settings field lost")
	}
	for _, name := range []string{".sn", ".pi"} {
		if _, err = os.Stat(filepath.Join(home, name)); !os.IsNotExist(err) {
			t.Fatal("foreign config touched")
		}
	}
}

func TestMissingEnvironmentFailsAndShellIsNotExecuted(t *testing.T) {
	t.Setenv("HYCODE_TEST_EMPTY", "")
	if _, err := ResolveValue("${HYCODE_TEST_EMPTY}"); err == nil {
		t.Fatal("missing secret accepted")
	}
	if _, err := ResolveValue("!printf secret"); err == nil {
		t.Fatal("shell config accepted")
	}
}

func TestHomeExpansionAndInvalidModelBudget(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HYCODE_CODING_AGENT_DIR", home)
	if ExpandPath("~") != home || ExpandPath("~/a") != filepath.Join(home, "a") {
		t.Fatal("home expansion")
	}
	if err := WriteJSON(filepath.Join(home, "models.json"), map[string]any{"providers": map[string]any{"bad": map[string]any{"api": "openai-responses", "baseUrl": "https://example.test", "models": []any{map[string]any{"id": "test", "contextWindow": -1}}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(home); err == nil {
		t.Fatal("invalid context budget accepted")
	}
}

func TestNullConfigDoesNotBecomeAnEmptyObject(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(path, []byte("null\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var values map[string]string
	if err := ReadJSON(path, &values); err == nil {
		t.Fatal("null configuration accepted")
	}
}
