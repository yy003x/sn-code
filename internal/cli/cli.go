package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/yy003x/sn-code/internal/acp"
	"github.com/yy003x/sn-code/internal/agent"
	"github.com/yy003x/sn-code/internal/ai"
	"github.com/yy003x/sn-code/internal/auth"
	"github.com/yy003x/sn-code/internal/buildinfo"
	"github.com/yy003x/sn-code/internal/config"
	"github.com/yy003x/sn-code/internal/diagnostic"
	"github.com/yy003x/sn-code/internal/mcpclient"
	"github.com/yy003x/sn-code/internal/session"
	"github.com/yy003x/sn-code/internal/tools"
	"github.com/yy003x/sn-code/internal/tui"
	"golang.org/x/term"
)

const help = `sn-code - AI coding assistant (Go)

Usage:
  sn-code [options] [prompt...]       Interactive TUI
  sn-code --print [options] <prompt>  Run a task and print the final answer
  sn-code --mode json <prompt>        Stream newline-delimited JSON events
  sn-code acp [--model provider/id]   Serve editors over ACP v1 stdio
  sn-code auth login|status|logout [provider]
  sn-code sessions                    List sessions for the current directory
  sn-code sessions import <path>      Import a historical Runtime coding session
  sn-code sessions repair <path> [--apply]  Preview/apply tail repair with backup
  sn-code doctor [--json] [--model <id>] [--cwd <dir>]  Offline readiness checks

Options:
  -p, --print                   Noninteractive task; stdin can provide the prompt
  --model <provider/id>          Select a model from the built-in/custom catalog
  --provider <id>                Qualify --model with a provider
  --list-models [filter]         List models without calling any provider
  --mode text|json               Text result or structured event stream
  --thinking <level>             off|minimal|low|medium|high|xhigh|max
  --max-tokens <n>               Maximum model output tokens
  --max-turns <n>                Maximum model turns per task (default 64)
  --max-tool-calls <n>           Tool call budget per task (default 100)
  --timeout <duration>          Task deadline (default 30m)
  --model-timeout <duration>    Model call deadline including retries (default 10m)
  --idle-timeout <duration>     Provider stream idle limit (default 90s)
  --attempts <n>                Model attempts before output (default 3, max 10)
  --permissions <mode>         read-only|workspace|confirm|trusted (default workspace)
  --diagnostics                Record request metadata, without conversation content
  -c, --continue                 Resume the most recent session in this directory
  -r, --resume <path-or-id>       Resume a session
  --session <path-or-id>         Same as --resume
  --no-session                  Do not persist this conversation
  --tools <names>                Restrict tools to a comma-separated list
  --no-tools                    Disable all tools
  --no-skills                   Disable Skill discovery
  --no-mcp                      Do not connect MCP servers
  --trust-project               Allow the current project's MCP configuration
  --no-extensions               Explicitly ignore configured TS extensions/packages
  --system-prompt <text|@file>   Replace the base system prompt
  --append-system-prompt <text|@file>
  --cwd <directory>             Set the working directory
  -h, --help                    Show this help
  -v, --version                 Show product version

Configuration: ~/.sn/agents, overridden by SN_CODE_AGENT_DIR.
Models/auth/sessions are owned by sn-code. Configuration is separate from sn-cli profiles.
TUI: /model /resume /compact /skills /mcp /login /help. Ctrl+C cancels a task.
TS extensions, npm packages and the complete Pi RPC/SDK protocol are deferred.
`

type options struct {
	print, json, noSession, noSkills, noMCP, noExtensions, noTools, trust, cont bool
	help, version, list                                                         bool
	model, provider, thinking, resume, cwd, system, append, tools, filter       string
	maxTokens, maxTurns                                                         int
	prompts                                                                     []string
	permissions                                                                 string
	maxToolCalls, attempts                                                      int
	timeout, modelTimeout, idleTimeout                                          time.Duration
	diagnostics                                                                 bool
}

func parse(args []string) (options, error) {
	o := options{maxTurns: 64, maxToolCalls: 100, attempts: 3, permissions: "workspace", timeout: 30 * time.Minute, modelTimeout: 10 * time.Minute, idleTimeout: 90 * time.Second}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			o.prompts = append(o.prompts, args[i+1:]...)
			break
		}
		name, value, hasValue := strings.Cut(arg, "=")
		next := func() (string, error) {
			if hasValue {
				return value, nil
			}
			i++
			if i >= len(args) {
				return "", fmt.Errorf("%s requires a value", name)
			}
			return args[i], nil
		}
		var err error
		switch name {
		case "-h", "--help":
			o.help = true
		case "-v", "--version":
			o.version = true
		case "-p", "--print":
			o.print = true
		case "--no-session":
			o.noSession = true
		case "--no-skills":
			o.noSkills = true
		case "--no-mcp":
			o.noMCP = true
		case "--no-extensions":
			o.noExtensions = true
		case "--no-tools":
			o.noTools = true
		case "--trust-project":
			o.trust = true
		case "-c", "--continue":
			o.cont = true
		case "--model", "--profile":
			o.model, err = next()
		case "--provider":
			o.provider, err = next()
		case "--thinking":
			o.thinking, err = next()
			if err == nil && !ai.ValidThinking(o.thinking) {
				err = fmt.Errorf("invalid thinking level %q", o.thinking)
			}
		case "-r", "--resume", "--session":
			o.resume, err = next()
		case "--cwd":
			o.cwd, err = next()
		case "--system-prompt":
			o.system, err = next()
		case "--append-system-prompt":
			o.append, err = next()
		case "--tools":
			o.tools, err = next()
		case "--permissions":
			o.permissions, err = next()
			if err == nil && !tools.ValidMode(o.permissions) {
				err = fmt.Errorf("permissions must be read-only, workspace, confirm or trusted")
			}
		case "--diagnostics":
			o.diagnostics = true
		case "--timeout", "--model-timeout", "--idle-timeout":
			var value string
			value, err = next()
			if err == nil {
				var d time.Duration
				d, err = time.ParseDuration(value)
				if err == nil && d <= 0 {
					err = fmt.Errorf("%s requires a positive duration", name)
				}
				switch name {
				case "--timeout":
					o.timeout = d
				case "--model-timeout":
					o.modelTimeout = d
				default:
					o.idleTimeout = d
				}
			}
		case "--max-tokens", "--max-turns", "--max-tool-calls", "--attempts":
			var s string
			s, err = next()
			if err == nil {
				n, e := strconv.Atoi(s)
				if e != nil || n <= 0 {
					err = fmt.Errorf("%s requires a positive integer", name)
				} else if name == "--max-tokens" {
					o.maxTokens = n
				} else if name == "--max-turns" {
					o.maxTurns = n
				} else if name == "--max-tool-calls" {
					o.maxToolCalls = n
				} else {
					o.attempts = n
					if n > 10 {
						err = fmt.Errorf("--attempts cannot exceed 10")
					}
				}
			}
		case "--mode":
			var mode string
			mode, err = next()
			if err == nil {
				switch mode {
				case "text":
				case "json":
					o.json = true
					o.print = true
				default:
					err = fmt.Errorf("mode %q is not available in this Go release; use text or json", mode)
				}
			}
		case "--list-models":
			o.list = true
			if hasValue {
				o.filter = value
			} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				o.filter = args[i]
			}
		default:
			if strings.HasPrefix(arg, "-") {
				return o, fmt.Errorf("unknown option %q", arg)
			}
			o.prompts = append(o.prompts, arg)
		}
		if err != nil {
			return o, err
		}
	}
	if o.noSession && (o.cont || o.resume != "") {
		return o, fmt.Errorf("--no-session cannot be used with --continue/--resume")
	}
	if o.cont && o.resume != "" {
		return o, fmt.Errorf("choose either --continue or --resume")
	}
	return o, nil
}

func Run(ctx context.Context, args []string, stdin *os.File, stdout, stderr io.Writer) (runErr error) {
	if len(args) > 0 && args[0] == "acp" {
		selector := ""
		if len(args) == 2 && args[1] == "--help" {
			_, err := fmt.Fprintln(stdout, "Usage: sn-code acp [--model provider/id]")
			return err
		}
		if len(args) > 1 {
			if len(args) != 3 || (args[1] != "--model" && args[1] != "--profile") {
				return fmt.Errorf("usage: sn-code acp [--model provider/id]")
			}
			selector = args[2]
		}
		return acp.NewServer(stdout, acp.Options{Version: buildinfo.Version, Factory: acp.Factory(selector)}).Serve(ctx, stdin)
	}
	terminalEmitted := false
	wantsJSON := false
	for i, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--mode=json" || (arg == "--mode" && i+1 < len(args) && args[i+1] == "json") {
			wantsJSON = true
		}
	}
	defer func() {
		if wantsJSON && runErr != nil && !terminalEmitted {
			e := ai.Terminal("", "", ai.Usage{}, runErr)
			e.Result.Error.Phase = "startup"
			_ = json.NewEncoder(stdout).Encode(e)
		}
	}()
	if len(args) > 0 && args[0] == "doctor" {
		return doctor(args[1:], stdout)
	}
	if len(args) > 0 && args[0] == "auth" {
		return runAuth(ctx, args[1:], stdout)
	}
	if len(args) > 0 && args[0] == "update" {
		return fmt.Errorf("sn-code is installed from Go source; update the checkout and run make install")
	}
	if len(args) > 0 && args[0] == "sessions" {
		if len(args) > 1 && args[1] == "import" {
			if len(args) != 3 {
				return fmt.Errorf("usage: sn-code sessions import <runtime-session.jsonl>")
			}
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			c, err := config.Load(cwd)
			if err != nil {
				return err
			}
			path, err := session.ImportRuntime(c.Dir, config.ExpandPath(args[2]), c.Select)
			if err != nil {
				return err
			}
			return json.NewEncoder(stdout).Encode(map[string]string{"path": path})
		}
		if len(args) > 1 {
			// 单独的 --apply 不是合法路径；漏写 path 时直接给出用法错误。
			if args[1] != "repair" || len(args) < 3 || len(args) > 4 || (len(args) == 3 && args[2] == "--apply") || (len(args) == 4 && args[3] != "--apply") {
				return fmt.Errorf("usage: sn-code sessions repair <path> [--apply]")
			}
			result, err := session.Repair(config.ExpandPath(args[2]), len(args) == 4)
			if err != nil {
				return err
			}
			return json.NewEncoder(stdout).Encode(result)
		}
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		dir, err := config.AgentDir()
		if err != nil {
			return err
		}
		list, err := session.Scan(dir, cwd)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(list)
	}
	o, err := parse(args)
	if err != nil {
		return err
	}
	if o.version {
		_, err = fmt.Fprintln(stdout, buildinfo.Version)
		return err
	}
	if o.help {
		_, err = io.WriteString(stdout, help)
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if o.cwd != "" {
		cwd, err = filepath.Abs(config.ExpandPath(o.cwd))
		if err != nil {
			return err
		}
		info, e := os.Stat(cwd)
		if e != nil {
			return e
		}
		if !info.IsDir() {
			return fmt.Errorf("--cwd must be a directory")
		}
	}
	c, err := config.Load(cwd)
	if err != nil {
		return err
	}
	if o.list {
		for _, model := range c.Models {
			if strings.Contains(strings.ToLower(model.Selector()+" "+model.Name), strings.ToLower(o.filter)) {
				if _, err = fmt.Fprintf(stdout, "%-46s %s (%s)\n", model.Selector(), model.Name, model.API); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if !o.noExtensions && (len(c.Settings.Extensions) > 0 || len(c.Settings.Packages) > 0) {
		return fmt.Errorf("TS extensions/packages are configured but not supported by the Go core; use --no-extensions to run explicitly without them")
	}
	if o.provider != "" {
		if o.model == "" {
			return fmt.Errorf("--provider requires --model")
		}
		o.model = o.provider + "/" + o.model
	}
	store := session.New(c.Dir, c.CWD, !o.noSession)
	pickSession := o.resume == "list"
	if pickSession && (o.print || !term.IsTerminal(int(stdin.Fd()))) {
		return fmt.Errorf("--resume list requires an interactive terminal")
	}
	if o.cont || (o.resume != "" && !pickSession) {
		path := o.resume
		if o.cont || !strings.ContainsAny(path, "/\\") {
			scan, e := session.Scan(c.Dir, c.CWD)
			if e != nil {
				return e
			}
			for _, issue := range scan.Issues {
				fmt.Fprintf(stderr, "session warning: %s: %s\n", issue.Path, issue.Error)
			}
			list := scan.Sessions
			if o.cont {
				if len(list) == 0 {
					return fmt.Errorf("no sessions for %s", c.CWD)
				}
				path = list[0].Path
			} else {
				var matches []string
				for _, s := range list {
					if strings.HasPrefix(s.ID, path) || (s.Name != "" && strings.HasPrefix(s.Name, path)) {
						matches = append(matches, s.Path)
					}
				}
				if len(matches) != 1 {
					return fmt.Errorf("session id %q matched %d sessions", path, len(matches))
				}
				path = matches[0]
			}
		}
		store, err = session.Resume(config.ExpandPath(path))
		if err != nil {
			return err
		}
		if !session.SameDirectory(store.Header.CWD, c.CWD) {
			store.Close()
			return fmt.Errorf("session belongs to %s; use --cwd", store.Header.CWD)
		}
		if o.model == "" {
			o.model = store.Model()
		}
	}
	defer func() {
		if err := store.Close(); err != nil {
			fmt.Fprintln(stderr, "closing session:", err)
		}
	}()
	selected, err := c.Select(o.model)
	if err != nil {
		return err
	}
	a, err := agent.New(c, selected, store, o.noSkills)
	if err != nil {
		return err
	}
	// TUI 可以切换到另一个文件，最终关闭当前持有的会话，而不只关闭启动时的文件。
	defer func() {
		if a.Store != store {
			if err := a.Store.Close(); err != nil {
				fmt.Fprintln(stderr, "closing session:", err)
			}
		}
	}()
	if o.thinking != "" {
		a.Thinking = o.thinking
	} else {
		chain := store.Chain()
		for i := len(chain) - 1; i >= 0; i-- {
			if chain[i].Type == "thinking_level_change" {
				a.Thinking = chain[i].Thinking
				break
			}
		}
	}
	a.MaxTurns = o.maxTurns
	a.MaxTokens = o.maxTokens
	a.MaxToolCalls = o.maxToolCalls
	a.Timeout = o.timeout
	a.Tools.Mode = o.permissions
	a.Client.Timeout = o.modelTimeout
	a.Client.IdleTimeout = o.idleTimeout
	a.Client.MaxAttempts = o.attempts
	if o.diagnostics {
		log, e := diagnostic.Open(c.Dir)
		if e != nil {
			fmt.Fprintln(stderr, "diagnostics unavailable:", e)
		} else {
			defer func() {
				if err := log.Close(); err != nil {
					fmt.Fprintln(stderr, "diagnostics close:", err)
				}
			}()
			warned := false
			a.Client.Observe = func(o ai.Observation) {
				if err := log.Write(o); err != nil && !warned {
					warned = true
					fmt.Fprintln(stderr, "diagnostics write:", err)
				}
			}
		}
	}
	a.CustomPrompt, err = promptText(o.system, c.CWD)
	if err != nil {
		return err
	}
	a.AppendPrompt, err = promptText(o.append, c.CWD)
	if err != nil {
		return err
	}
	var manager *mcpclient.Manager
	if !o.noMCP && !o.noTools {
		manager, err = mcpclient.Connect(ctx, c, a.Tools, o.trust)
		if err != nil {
			return err
		}
		defer func() {
			if err := manager.Close(); err != nil {
				fmt.Fprintln(stderr, "closing MCP:", err)
			}
		}()
	}
	if o.noTools {
		if err = a.Tools.Filter(nil); err != nil {
			return err
		}
	} else if o.tools != "" {
		if err = a.Tools.Filter(strings.Split(o.tools, ",")); err != nil {
			return err
		}
	}
	for _, w := range a.Resources.Warnings {
		fmt.Fprintln(stderr, "sn-code:", w)
	}
	var prompts []string
	for _, p := range o.prompts {
		p, err = promptText(p, c.CWD)
		if err != nil {
			return err
		}
		prompts = append(prompts, p)
	}
	prompt := strings.Join(prompts, " ")
	if !term.IsTerminal(int(stdin.Fd())) {
		b, err := io.ReadAll(io.LimitReader(stdin, (4<<20)+1))
		if err != nil {
			return err
		}
		if len(b) > 4<<20 {
			return fmt.Errorf("stdin exceeds 4 MiB")
		}
		if len(b) > 0 {
			if prompt != "" {
				prompt += "\n\n"
			}
			prompt += string(b)
		}
		o.print = true
	}
	if !o.print {
		var names []string
		if manager != nil {
			names = manager.Names
		}
		return tui.Run(ctx, a, prompt, names, pickSession)
	}
	if strings.TrimSpace(prompt) == "" {
		return fmt.Errorf("a prompt is required in noninteractive mode")
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var outputErr error
	emit := func(event ai.Event) {
		if o.json && outputErr == nil {
			outputErr = json.NewEncoder(stdout).Encode(event)
			if event.Type == "result" {
				terminalEmitted = true
			}
			if outputErr != nil {
				cancel()
			}
		} else if !o.json && event.Type == "tool_execution_start" {
			fmt.Fprintln(stderr, "[tool]", event.ToolName)
		}
	}
	answer, err := a.Run(runCtx, prompt, emit)
	if outputErr != nil {
		return outputErr
	}
	if err != nil {
		return err
	}
	if !o.json {
		_, err = fmt.Fprintln(stdout, answer.Text())
	}
	return err
}

func promptText(value, cwd string) (string, error) {
	if !strings.HasPrefix(value, "@") {
		return value, nil
	}
	path := config.ExpandPath(strings.TrimPrefix(value, "@"))
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, (2<<20)+1))
	if err != nil {
		return "", err
	}
	if len(b) > 2<<20 {
		return "", fmt.Errorf("prompt file exceeds 2 MiB: %s", path)
	}
	if strings.ContainsRune(string(b), 0) {
		return "", fmt.Errorf("prompt attachment is binary; ask the read tool to inspect %s", path)
	}
	return string(b), nil
}

func runAuth(ctx context.Context, args []string, out io.Writer) error {
	dir, err := config.AgentDir()
	if err != nil {
		return err
	}
	store := auth.Store{Dir: dir}
	if len(args) == 0 || args[0] == "status" {
		status, err := store.Status()
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(status)
	}
	provider := "openai-codex"
	if len(args) > 1 {
		provider = args[1]
	}
	switch args[0] {
	case "logout":
		return store.Logout(ctx, provider)
	case "login":
		if provider == "openai-codex" {
			method := "browser"
			if len(args) > 2 {
				if len(args) != 3 || args[2] != "--device" {
					return fmt.Errorf("usage: sn-code auth login openai-codex [--device]")
				}
				method = "device"
			}
			return store.Login(ctx, method, func(s string) { fmt.Fprintln(out, s) })
		}
		if len(args) != 4 || args[2] != "--env" || !config.ValidEnvName(args[3]) {
			return fmt.Errorf("usage: sn-code auth login <provider> --env ENV_NAME")
		}
		if os.Getenv(args[3]) == "" {
			return fmt.Errorf("environment variable %s is not set", args[3])
		}
		return store.Set(ctx, provider, auth.Credential{Type: "api_key", Key: "${" + args[3] + "}"})
	default:
		return errors.New("usage: sn-code auth login|status|logout [provider]")
	}
}
