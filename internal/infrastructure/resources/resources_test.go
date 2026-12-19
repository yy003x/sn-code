package resources

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yy003x/sn-code/internal/infrastructure/config"
)

func TestSkillsDiscoveryAndProjectInstructionOrder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, "agent")
	cwd := filepath.Join(home, "project")
	files := map[string]string{
		filepath.Join(dir, "skills", "demo", "SKILL.md"):                    "---\nname: demo\ndescription: A useful task\n---\nRead relative file ./guide.md",
		filepath.Join(cwd, ".sn", "agents", "skills", "manual", "SKILL.md"): "---\nname: manual\ndescription: Manual only\ndisable-model-invocation: true\n---\nManual body",
		filepath.Join(home, "AGENTS.md"):                                    "PARENT_RULE",
		filepath.Join(cwd, "AGENTS.md"):                                     "PROJECT_RULE",
	}
	for path, content := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	r, err := Load(&config.Config{Dir: dir, CWD: cwd}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Skills) != 2 {
		t.Fatalf("skills %v", r.Skills)
	}
	system := r.System(cwd, "", "")
	if !strings.Contains(system, "A useful task") || strings.Contains(system, "Manual only") {
		t.Fatal("manual skill exposed to model")
	}
	if strings.Index(system, "PARENT_RULE") > strings.Index(system, "PROJECT_RULE") {
		t.Fatal("instruction order")
	}
	prompt, err := r.Expand("/skill:manual do this")
	if err != nil || !strings.Contains(prompt, "Manual body") || !strings.Contains(prompt, "do this") {
		t.Fatal(prompt, err)
	}
}
