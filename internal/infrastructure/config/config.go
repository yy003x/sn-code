package config

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/yy003x/sn-code/internal/infrastructure/ai"
)

//go:embed catalog.json
var catalog []byte

type Settings struct {
	Profiles        map[string]string `json:"profiles"`
	DefaultProvider string            `json:"defaultProvider"`
	DefaultModel    string            `json:"defaultModel"`
	Thinking        string            `json:"defaultThinkingLevel"`
	Skills          []string          `json:"skills"`
	Extensions      []json.RawMessage `json:"extensions"`
	Packages        []json.RawMessage `json:"packages"`
	Compaction      struct {
		Enabled          *bool `json:"enabled"`
		ReserveTokens    int   `json:"reserveTokens"`
		KeepRecentTokens int   `json:"keepRecentTokens"`
	} `json:"compaction"`
}

type Config struct {
	Dir      string
	CWD      string
	Settings Settings
	Models   []ai.Model
}

func AgentDir() (string, error) {
	if dir := os.Getenv("SN_CODE_AGENT_DIR"); dir != "" {
		return filepath.Abs(ExpandPath(dir))
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".sn", "agents"), nil
}

func (c *Config) ConfigFiles(name string) []string {
	user := filepath.Join(c.Dir, name)
	project := filepath.Join(c.CWD, ".sn", "agents", name)
	if user == project {
		return []string{user}
	}
	return []string{user, project}
}

func ExpandPath(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			if path == "~" {
				return h
			}
			return filepath.Join(h, strings.TrimPrefix(path, "~/"))
		}
	}
	return path
}

func Load(cwd string) (*Config, error) {
	dir, err := AgentDir()
	if err != nil {
		return nil, err
	}
	cwd, err = filepath.Abs(cwd)
	if err != nil {
		return nil, err
	}
	c := &Config{Dir: dir, CWD: cwd}
	merged := map[string]json.RawMessage{}
	for _, path := range c.ConfigFiles("settings.json") {
		var data map[string]json.RawMessage
		if err := ReadJSON(path, &data); err != nil {
			return nil, err
		}
		for k, v := range data {
			merged[k] = v
		}
	}
	b, _ := json.Marshal(merged)
	if err := json.Unmarshal(b, &c.Settings); err != nil {
		return nil, fmt.Errorf("settings.json: %w", err)
	}
	if c.Settings.Thinking == "" {
		c.Settings.Thinking = "off"
	}
	if !ai.ValidThinking(c.Settings.Thinking) {
		return nil, fmt.Errorf("invalid defaultThinkingLevel %q", c.Settings.Thinking)
	}
	if c.Settings.Compaction.ReserveTokens < 0 || c.Settings.Compaction.KeepRecentTokens < 0 {
		return nil, fmt.Errorf("compaction token budgets cannot be negative")
	}
	if err := json.Unmarshal(catalog, &c.Models); err != nil {
		return nil, err
	}
	var doc struct {
		Providers map[string]json.RawMessage `json:"providers"`
	}
	if err := ReadJSON(filepath.Join(dir, "models.json"), &doc); err != nil {
		return nil, err
	}
	for provider, raw := range doc.Providers {
		var p struct {
			API            string                     `json:"api"`
			BaseURL        string                     `json:"baseUrl"`
			APIKey         string                     `json:"apiKey"`
			Headers        map[string]string          `json:"headers"`
			AuthHeader     *bool                      `json:"authHeader"`
			Models         []json.RawMessage          `json:"models"`
			ModelOverrides map[string]json.RawMessage `json:"modelOverrides"`
			Compat         map[string]any             `json:"compat"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, fmt.Errorf("models.json provider %s: %w", provider, err)
		}
		for i := range c.Models {
			if c.Models[i].Provider == provider {
				m := &c.Models[i]
				id := m.ID
				if p.API != "" {
					m.API = p.API
				}
				if p.BaseURL != "" {
					m.BaseURL = p.BaseURL
				}
				if override := p.ModelOverrides[m.ID]; override != nil {
					if err := json.Unmarshal(override, m); err != nil {
						return nil, err
					}
				}
				m.KeySource = p.APIKey
				m.ID = id
				m.Provider = provider
				m.AuthHeader = p.AuthHeader
				m.Headers = mergeHeaders(m.Headers, p.Headers)
				m.Compat = mergeCompat(m.Compat, p.Compat)
			}
		}
		for _, rawModel := range p.Models {
			m := ai.Model{Provider: provider, API: p.API, BaseURL: p.BaseURL, ContextWindow: 128000, MaxTokens: 8192, Headers: mergeHeaders(nil, p.Headers), Compat: mergeCompat(nil, p.Compat)}
			for _, base := range c.Models {
				if base.Provider == provider {
					if m.API == "" {
						m.API = base.API
					}
					if m.BaseURL == "" {
						m.BaseURL = base.BaseURL
					}
					break
				}
			}
			if err := json.Unmarshal(rawModel, &m); err != nil {
				return nil, err
			}
			m.Provider = provider
			m.KeySource = p.APIKey
			m.AuthHeader = p.AuthHeader
			if m.ID == "" || m.API == "" || m.BaseURL == "" {
				return nil, fmt.Errorf("models.json provider %s: model id, api and baseUrl are required", provider)
			}
			if m.Name == "" {
				m.Name = m.ID
			}
			found := false
			for i := range c.Models {
				if c.Models[i].Selector() == m.Selector() {
					c.Models[i] = m
					found = true
					break
				}
			}
			if !found {
				c.Models = append(c.Models, m)
			}
		}
	}
	for _, m := range c.Models {
		if m.ContextWindow <= 0 || m.MaxTokens <= 0 {
			return nil, fmt.Errorf("model %s requires positive contextWindow/maxTokens", m.Selector())
		}
		u, err := url.Parse(m.BaseURL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return nil, fmt.Errorf("model %s has invalid baseUrl", m.Selector())
		}
		switch m.API {
		case "anthropic-messages", "openai-completions", "openai-responses", "openai-codex-responses":
		default:
			return nil, fmt.Errorf("model %s uses unsupported API %q", m.Selector(), m.API)
		}
	}
	sort.Slice(c.Models, func(i, j int) bool { return c.Models[i].Selector() < c.Models[j].Selector() })
	return c, nil
}

func mergeCompat(a, b map[string]any) map[string]any {
	result := map[string]any{}
	for k, v := range a {
		result[k] = v
	}
	for k, v := range b {
		result[k] = v
	}
	return result
}

func mergeHeaders(a, b map[string]string) map[string]string {
	result := map[string]string{}
	for k, v := range a {
		result[k] = v
	}
	for k, v := range b {
		result[k] = v
	}
	return result
}

func (c *Config) Select(selector string) (ai.Model, error) {
	if selector == "" && c.Settings.DefaultModel != "" {
		selector = c.Settings.DefaultProvider + "/" + c.Settings.DefaultModel
	}
	if alias, ok := c.Settings.Profiles[selector]; ok {
		if alias == "" {
			return ai.Model{}, fmt.Errorf("empty model for profile %q", selector)
		}
		selector = alias
	}
	if selector == "" {
		selector = "openai/gpt-4.1"
	}
	var matches []ai.Model
	for _, m := range c.Models {
		if m.Selector() == selector {
			return m, nil
		}
		if m.ID == selector {
			matches = append(matches, m)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return ai.Model{}, fmt.Errorf("ambiguous model %q; use provider/model", selector)
	}
	return ai.Model{}, fmt.Errorf("unknown model %q; run sn-code --list-models", selector)
}

func ReadJSON(path string, target any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		return fmt.Errorf("%s: expected a JSON object, got null", path)
	}
	if err = json.Unmarshal(b, target); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// 原子替换只发布完整文件；认证和会话目录始终限当前用户访问。
func WriteJSON(path string, value any) error {
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".sn-code-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

var envReference = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidEnvName 约束可作为凭据引用的环境变量名，CLI 与 TUI 共用同一规则。
func ValidEnvName(name string) bool { return envNamePattern.MatchString(name) }

func ResolveValue(value string) (string, error) {
	if strings.HasPrefix(value, "!") {
		return "", fmt.Errorf("shell-evaluated configuration is not supported; use an environment variable")
	}
	var missing string
	result := envReference.ReplaceAllStringFunc(value, func(s string) string {
		name := envReference.FindStringSubmatch(s)[1]
		v, ok := os.LookupEnv(name)
		if !ok || v == "" {
			missing = name
		}
		return v
	})
	if missing != "" {
		return "", fmt.Errorf("environment variable %s is not set", missing)
	}
	return result, nil
}

func (c *Config) SaveModel(m ai.Model) error {
	path := filepath.Join(c.Dir, "settings.json")
	v := map[string]json.RawMessage{}
	if err := ReadJSON(path, &v); err != nil {
		return err
	}
	v["defaultProvider"], _ = json.Marshal(m.Provider)
	v["defaultModel"], _ = json.Marshal(m.ID)
	if err := WriteJSON(path, v); err != nil {
		return err
	}
	c.Settings.DefaultProvider = m.Provider
	c.Settings.DefaultModel = m.ID
	return nil
}
