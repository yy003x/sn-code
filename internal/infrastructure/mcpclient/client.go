package mcpclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/yy003x/sn-code/internal/infrastructure/ai"
	"github.com/yy003x/sn-code/internal/infrastructure/buildinfo"
	"github.com/yy003x/sn-code/internal/infrastructure/config"
	"github.com/yy003x/sn-code/internal/infrastructure/tools"
)

type Server struct {
	Type        string            `json:"type"`
	Command     string            `json:"command"`
	Args        []string          `json:"args"`
	Env         map[string]string `json:"env"`
	CWD         string            `json:"cwd"`
	URL         string            `json:"url"`
	Headers     map[string]string `json:"headers"`
	Enabled     *bool             `json:"enabled"`
	Description string            `json:"description"`
	Timeout     float64           `json:"timeout"`
	OAuth       json.RawMessage   `json:"oauth"`
}

type Manager struct {
	sessions []*mcp.ClientSession
	Names    []string
}

func (m *Manager) Close() error {
	var errs []error
	for _, s := range m.sessions {
		errs = append(errs, s.Close())
	}
	m.sessions = nil
	return errors.Join(errs...)
}

type headerTransport struct {
	headers map[string]string
	base    http.RoundTripper
}

func (t headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header = req.Header.Clone()
	for k, v := range t.headers {
		r.Header.Set(k, v)
	}
	return t.base.RoundTrip(r)
}

func Connect(ctx context.Context, c *config.Config, registry *tools.Registry, trustProject bool) (*Manager, error) {
	configs := map[string]json.RawMessage{}
	for i, path := range c.ConfigFiles("mcp.json") {
		b, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if i == 1 && !trustProject {
			return nil, fmt.Errorf("project MCP configuration requires --trust-project before starting its commands: %s", path)
		}
		var doc struct {
			Servers map[string]json.RawMessage `json:"mcpServers"`
		}
		if err = json.Unmarshal(b, &doc); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		for name, value := range doc.Servers {
			configs[name] = value
		}
	}
	m := &Manager{}
	success := false
	defer func() {
		if !success {
			m.Close()
		}
	}()
	names := make([]string, 0, len(configs))
	for name := range configs {
		names = append(names, name)
	}
	sort.Strings(names)
	valid := regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	for _, name := range names {
		if !valid.MatchString(name) {
			return nil, fmt.Errorf("invalid MCP server name %q", name)
		}
		var s Server
		decoder := json.NewDecoder(bytes.NewReader(configs[name]))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&s); err != nil {
			return nil, fmt.Errorf("MCP %s config: %w", name, err)
		}
		if s.Enabled != nil && !*s.Enabled {
			continue
		}
		if len(s.OAuth) > 0 {
			return nil, fmt.Errorf("MCP %s OAuth is deferred; configure explicit headers or disable this server", name)
		}
		if (s.Command == "") == (s.URL == "") {
			return nil, fmt.Errorf("MCP %s requires exactly one of command or url", name)
		}
		timeout := time.Duration(s.Timeout * float64(time.Second))
		if timeout <= 0 {
			timeout = 60 * time.Second
		}
		var transport mcp.Transport
		if s.Command != "" {
			if s.Type != "" && s.Type != "stdio" {
				return nil, fmt.Errorf("MCP %s has invalid transport %s", name, s.Type)
			}
			cmd := exec.Command(s.Command, s.Args...)
			cmd.Dir = c.CWD
			cmd.Stderr = os.Stderr
			if s.CWD != "" {
				cmd.Dir = config.ExpandPath(s.CWD)
				if !filepath.IsAbs(cmd.Dir) {
					cmd.Dir = filepath.Join(c.CWD, cmd.Dir)
				}
			}
			values := map[string]string{}
			for _, entry := range os.Environ() {
				k, v, _ := strings.Cut(entry, "=")
				values[k] = v
			}
			for k, v := range s.Env {
				resolved, err := config.ResolveValue(v)
				if err != nil {
					return nil, fmt.Errorf("MCP %s: %w", name, err)
				}
				values[k] = resolved
			}
			for k, v := range values {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
			transport = &mcp.CommandTransport{Command: cmd, TerminateDuration: time.Second}
		} else {
			if s.Type != "" && s.Type != "http" && s.Type != "streamable-http" {
				return nil, fmt.Errorf("MCP %s: unsupported transport %s", name, s.Type)
			}
			u, err := url.Parse(s.URL)
			if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
				return nil, fmt.Errorf("MCP %s: invalid HTTP URL", name)
			}
			headers := map[string]string{}
			for k, v := range s.Headers {
				value, err := config.ResolveValue(v)
				if err != nil {
					return nil, err
				}
				headers[k] = value
			}
			transport = &mcp.StreamableClientTransport{Endpoint: s.URL, HTTPClient: &http.Client{Transport: headerTransport{headers, http.DefaultTransport}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, MaxRetries: -1}
		}
		client := mcp.NewClient(&mcp.Implementation{Name: "sn-code", Version: buildinfo.Version}, nil)
		client.AddRoots(&mcp.Root{URI: (&url.URL{Scheme: "file", Path: c.CWD}).String(), Name: filepath.Base(c.CWD)})
		initCtx, cancel := context.WithTimeout(ctx, min(timeout, 30*time.Second))
		session, err := client.Connect(initCtx, transport, nil)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("MCP %s connect: %w", name, err)
		}
		m.sessions = append(m.sessions, session)
		m.Names = append(m.Names, name)
		listCtx, cancel := context.WithTimeout(ctx, timeout)
		for tool, err := range session.Tools(listCtx, nil) {
			if err != nil {
				cancel()
				return nil, fmt.Errorf("MCP %s tools: %w", name, err)
			}
			toolName := "mcp__" + name + "__" + tool.Name
			if len(toolName) > 64 || !valid.MatchString(toolName) {
				cancel()
				return nil, fmt.Errorf("MCP tool name cannot be exposed to model: %s", toolName)
			}
			params, err := json.Marshal(tool.InputSchema)
			if err != nil {
				cancel()
				return nil, err
			}
			remoteName := tool.Name
			err = registry.Add(ai.Tool{Name: toolName, Description: tool.Description, Parameters: params}, func(ctx context.Context, args json.RawMessage) ([]ai.Block, error) {
				ctx, cancel := context.WithTimeout(ctx, timeout)
				defer cancel()
				result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: remoteName, Arguments: args})
				if err != nil {
					return nil, err
				}
				var blocks []ai.Block
				for _, content := range result.Content {
					switch b := content.(type) {
					case *mcp.TextContent:
						text := b.Text
						if len(text) > tools.MaxOutput {
							text = strings.ToValidUTF8(text[:tools.MaxOutput], "") + "\n[MCP output truncated]"
						}
						blocks = append(blocks, ai.Block{Type: "text", Text: text})
					case *mcp.ImageContent:
						blocks = append(blocks, ai.Block{Type: "image", Data: base64.StdEncoding.EncodeToString(b.Data), MimeType: b.MIMEType})
					default:
						raw, err := json.Marshal(content)
						if err != nil {
							return nil, err
						}
						if len(raw) > tools.MaxOutput {
							raw = raw[:tools.MaxOutput]
						}
						blocks = append(blocks, ai.Block{Type: "text", Text: strings.ToValidUTF8(string(raw), "")})
					}
				}
				if len(blocks) == 0 && result.StructuredContent != nil {
					b, err := json.Marshal(result.StructuredContent)
					if err != nil {
						return nil, err
					}
					blocks = append(blocks, ai.Block{Type: "text", Text: string(b)})
				}
				if result.IsError {
					return blocks, fmt.Errorf("MCP tool reported an error")
				}
				return blocks, nil
			})
			if err != nil {
				cancel()
				return nil, err
			}
		}
		cancel()
	}
	success = true
	return m, nil
}
