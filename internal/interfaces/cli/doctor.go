package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/yy003x/sn-code/internal/infrastructure/ai"
	"github.com/yy003x/sn-code/internal/infrastructure/auth"
	"github.com/yy003x/sn-code/internal/infrastructure/config"
	"github.com/yy003x/sn-code/internal/infrastructure/mcpclient"
	"github.com/yy003x/sn-code/internal/infrastructure/session"
)

type checkResult struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// syscall 包不导出 POSIX access 位；数值与 unistd.h 的 W_OK/X_OK 对应。
const (
	accessWritable   uint32 = 0x2
	accessExecutable uint32 = 0x1
)

func doctor(args []string, out io.Writer) error {
	o := options{}
	jsonOutput := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--json":
			jsonOutput = true
		case "--model", "--cwd":
			name := args[i]
			i++
			if i == len(args) {
				return fmt.Errorf("%s requires a value", name)
			}
			if name == "--model" {
				o.model = args[i]
			} else {
				o.cwd = config.ExpandPath(args[i])
			}
		default:
			return fmt.Errorf("usage: sn-code doctor [--json] [--model <id>] [--cwd <dir>]")
		}
	}
	if o.cwd == "" {
		var err error
		o.cwd, err = os.Getwd()
		if err != nil {
			return err
		}
	}
	var checks []checkResult
	failures := 0
	add := func(name, detail string, err error) {
		status := "ok"
		if err != nil {
			status = "error"
			detail = ai.SafeText(err.Error())
			failures++
		}
		checks = append(checks, checkResult{name, status, detail})
	}
	c, err := config.Load(o.cwd)
	add("configuration", "models and settings loaded locally", err)
	if err == nil {
		info, e := os.Stat(c.CWD)
		if e == nil && !info.IsDir() {
			e = fmt.Errorf("cwd is not a directory")
		}
		add("cwd", c.CWD, e)
		m, e := c.Select(o.model)
		add("model", m.Selector(), e)
		if e == nil {
			add("credentials", "local credentials available; no network verification", (auth.Store{Dir: c.Dir}).Check(m))
		}
		for _, name := range []string{"bash", "git"} {
			path, e := exec.LookPath(name)
			add("executable:"+name, path, e)
		}
		for _, path := range []string{c.Dir, filepath.Join(c.Dir, "sessions"), filepath.Join(c.Dir, "tool-output"), filepath.Join(c.Dir, "logs")} {
			ancestor := path
			var info os.FileInfo
			for {
				info, e = os.Stat(ancestor)
				if !os.IsNotExist(e) || filepath.Dir(ancestor) == ancestor {
					break
				}
				ancestor = filepath.Dir(ancestor)
			}
			if e == nil {
				if !info.IsDir() {
					e = fmt.Errorf("expected a directory: %s", ancestor)
				} else {
					e = syscall.Access(ancestor, accessWritable|accessExecutable)
				}
			}
			add("writable:"+path, "checked existing ancestor without creating files: "+ancestor, e)
		}
		status, e := (auth.Store{Dir: c.Dir}).Status()
		add("auth-store", fmt.Sprintf("%d local credential entries", len(status)), e)
		scan, e := session.Scan(c.Dir, c.CWD)
		add("sessions", fmt.Sprintf("%d usable sessions", len(scan.Sessions)), e)
		for _, issue := range scan.Issues {
			add("session:"+issue.Path, "", fmt.Errorf("%s", issue.Error))
		}
		for index, path := range c.ConfigFiles("mcp.json") {
			var doc struct {
				Servers map[string]json.RawMessage `json:"mcpServers"`
			}
			e := config.ReadJSON(path, &doc)
			add("mcp-config:"+path, "parsed without connecting", e)
			if e != nil {
				continue
			}
			for name, raw := range doc.Servers {
				var server mcpclient.Server
				d := json.NewDecoder(bytes.NewReader(raw))
				d.DisallowUnknownFields()
				e = d.Decode(&server)
				if e == nil && server.Enabled != nil && !*server.Enabled {
					checks = append(checks, checkResult{"mcp:" + name, "disabled", ""})
					continue
				}
				if e == nil && (server.Command == "") == (server.URL == "") {
					e = fmt.Errorf("requires exactly one of command or url")
				}
				if e == nil && len(server.OAuth) > 0 {
					e = fmt.Errorf("MCP OAuth is not supported")
				}
				if e == nil && server.Command != "" {
					if server.Type != "" && server.Type != "stdio" {
						e = fmt.Errorf("command requires stdio transport")
					}
					cwd := c.CWD
					if server.CWD != "" {
						cwd = config.ExpandPath(server.CWD)
						if !filepath.IsAbs(cwd) {
							cwd = filepath.Join(c.CWD, cwd)
						}
					}
					if e == nil {
						info, err := os.Stat(cwd)
						e = err
						if e == nil && !info.IsDir() {
							e = fmt.Errorf("MCP cwd is not a directory")
						}
					}
					if e == nil {
						command := server.Command
						if strings.ContainsRune(command, filepath.Separator) && !filepath.IsAbs(command) {
							command = filepath.Join(cwd, command)
						}
						_, e = exec.LookPath(command)
					}
				}
				if e == nil && server.URL != "" {
					u, err := url.Parse(server.URL)
					if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
						e = fmt.Errorf("MCP URL must be an absolute HTTP(S) URL")
					}
					if server.Type != "" && server.Type != "http" && server.Type != "streamable-http" {
						e = fmt.Errorf("URL requires HTTP transport")
					}
				}
				if e == nil {
					for _, v := range server.Env {
						if _, e = config.ResolveValue(v); e != nil {
							break
						}
					}
				}
				if e == nil {
					for _, v := range server.Headers {
						if _, e = config.ResolveValue(v); e != nil {
							break
						}
					}
				}
				detail := "configuration parsed; server was not started or contacted"
				if index == 1 {
					detail += "; requires --trust-project at launch"
				}
				add("mcp:"+name, detail, e)
			}
		}
		if len(c.Settings.Extensions) > 0 || len(c.Settings.Packages) > 0 {
			add("extensions", "", fmt.Errorf("TS extensions/packages require --no-extensions to explicitly ignore them"))
		}
	}
	if jsonOutput {
		if err := json.NewEncoder(out).Encode(struct {
			SchemaVersion int           `json:"schemaVersion"`
			OK            bool          `json:"ok"`
			Checks        []checkResult `json:"checks"`
		}{1, failures == 0, checks}); err != nil {
			return err
		}
	} else {
		for _, c := range checks {
			if _, err := fmt.Fprintf(out, "%s: %s — %s\n", c.Name, c.Status, strings.ReplaceAll(c.Detail, "\n", " ")); err != nil {
				return err
			}
		}
	}
	if failures > 0 {
		return fmt.Errorf("doctor found %d failing checks", failures)
	}
	return nil
}
