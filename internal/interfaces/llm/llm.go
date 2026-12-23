// Package llm 是 sn-llm 的命令行入口：解码参数与输入，调用 application/call 发出单次模型请求，
// 再按输出模式编码结果。它不引用 Agent、TUI、MCP 或工具。
package llm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/yy003x/sn-code/internal/application/call"
	"github.com/yy003x/sn-code/internal/infrastructure/ai"
	"github.com/yy003x/sn-code/internal/infrastructure/buildinfo"
	"github.com/yy003x/sn-code/internal/infrastructure/config"
	"github.com/yy003x/sn-code/internal/infrastructure/diagnostic"
	"github.com/yy003x/sn-code/internal/interfaces/promptarg"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

const help = `sn-llm - call model APIs directly

Usage: sn-llm [options] [prompt...]

Send one request to a model API and print the reply. Tools are never executed:
requested tool calls are returned with state requires_action. Models, aliases
and credentials are shared with sn-code (~/.sn/agents, SN_CODE_AGENT_DIR);
log in with sn-code auth login <provider>.

Input:
  prompt...                      Prompt text, @file reads a file; piped stdin is appended
  --system <text|@file>          System prompt
  --image <path>                 Attach a PNG, JPEG, GIF or WebP image (repeatable)
  --request-file <path|->        JSON with system, messages, tools and options (docs/llm.md);
                                 excludes prompt, --system, --image and generation options

Model and generation:
  --model <provider/id>          Model from the built-in catalog or models.json
  --provider <id>                Qualify --model with a provider
  --thinking <level>             off|minimal|low|medium|high|xhigh|max
  --max-tokens <n>               Maximum output tokens (not for Codex Responses)
  --temperature <0-2>            Sampling temperature
  --top-p <0-1>                  Nucleus sampling
  --stop <text>                  Stop sequence, repeatable up to 4 (not for Responses APIs)
  --param <key=JSON>             Provider-specific request body field (repeatable)
  --no-stream                    Ask the provider for a whole response instead of SSE

Output and transport:
  --mode text|json|events|raw    text: reply text; json: one {"state","message"} object;
                                 events: NDJSON events ending with a result event;
                                 raw: provider request body and response bodies
  --timeout <duration>           Model call deadline including retries (default 10m)
  --idle-timeout <duration>      Provider idle limit (default 90s)
  --attempts <n>                 Attempts before any output (default 3, max 10)
  --diagnostics                  Record request metadata, without content
  -h, --help                     Show this help
  -v, --version                  Show product version
`

const (
	maxImageBytes   = 20 << 20
	maxRequestBytes = 64 << 20
)

type options struct {
	model, provider, system, requestFile, mode          string
	prompts, images                                     []string
	generation                                          call.Generation
	generationSet, noStream, diagnostics, help, version bool
	timeout, idleTimeout                                time.Duration
	attempts                                            int
}

func parse(args []string) (options, error) {
	o := options{mode: "text", attempts: 3, timeout: 10 * time.Minute, idleTimeout: 90 * time.Second}
	var firstErr error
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
		var v string
		switch name {
		case "-h", "--help":
			o.help = true
		case "-v", "--version":
			o.version = true
		case "--no-stream":
			o.noStream = true
		case "--diagnostics":
			o.diagnostics = true
		case "--model", "--profile":
			o.model, err = next()
		case "--provider":
			o.provider, err = next()
		case "--system":
			o.system, err = next()
		case "--request-file":
			o.requestFile, err = next()
		case "--image":
			if v, err = next(); err == nil {
				o.images = append(o.images, v)
			}
		case "--mode":
			if v, err = next(); err == nil {
				switch v {
				case "text", "json", "events", "raw":
					o.mode = v
				default:
					err = fmt.Errorf("mode must be text, json, events or raw")
				}
			}
		case "--thinking":
			o.generationSet = true
			if o.generation.Thinking, err = next(); err == nil && !ai.ValidThinking(o.generation.Thinking) {
				err = fmt.Errorf("invalid thinking level %q", o.generation.Thinking)
			}
		case "--max-tokens", "--attempts":
			if v, err = next(); err == nil {
				n, e := strconv.Atoi(v)
				switch {
				case e != nil || n <= 0:
					err = fmt.Errorf("%s requires a positive integer", name)
				case name == "--attempts" && n > 10:
					err = fmt.Errorf("--attempts cannot exceed 10")
				case name == "--attempts":
					o.attempts = n
				default:
					o.generationSet = true
					o.generation.MaxTokens = &n
				}
			}
		case "--temperature", "--top-p":
			if v, err = next(); err == nil {
				f, e := strconv.ParseFloat(v, 64)
				if e != nil {
					err = fmt.Errorf("%s requires a number", name)
				} else if name == "--temperature" {
					o.generation.Temperature = &f
				} else {
					o.generation.TopP = &f
				}
				o.generationSet = true
			}
		case "--stop":
			if v, err = next(); err == nil {
				o.generationSet = true
				o.generation.Stop = append(o.generation.Stop, v)
			}
		case "--param":
			if v, err = next(); err == nil {
				o.generationSet = true
				err = addParam(&o.generation, v)
			}
		case "--timeout", "--idle-timeout":
			if v, err = next(); err == nil {
				d, e := time.ParseDuration(v)
				if e != nil || d <= 0 {
					err = fmt.Errorf("%s requires a positive duration", name)
				} else if name == "--timeout" {
					o.timeout = d
				} else {
					o.idleTimeout = d
				}
			}
		default:
			if strings.HasPrefix(arg, "-") {
				err = fmt.Errorf("unknown option %q", arg)
			} else {
				o.prompts = append(o.prompts, arg)
			}
		}
		// 保留第一个错误，继续按相同的选项边界解析后续 --mode，供失败输出使用。
		if firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return o, firstErr
	}
	if o.requestFile != "" && (len(o.prompts) > 0 || o.system != "" || len(o.images) > 0 || o.generationSet) {
		return o, fmt.Errorf("--request-file cannot be combined with a prompt, --system, --image or generation options")
	}
	if o.provider != "" {
		if o.model == "" {
			return o, fmt.Errorf("--provider requires --model")
		}
		o.model = o.provider + "/" + o.model
	}
	return o, nil
}

// addParam 只接受单个合法 JSON 值；同名字段重复出现时报错，不做静默覆盖。
func addParam(g *call.Generation, spec string) error {
	key, raw, ok := strings.Cut(spec, "=")
	if !ok {
		return fmt.Errorf("--param requires key=JSON")
	}
	if err := ai.CheckExtraKey(key); err != nil {
		return err
	}
	if _, exists := g.ExtraBody[key]; exists {
		return fmt.Errorf("--param %s is given more than once", key)
	}
	var compact bytes.Buffer
	// Compact 校验完整输入，只接受一个 JSON 值及其前后的空白。
	if err := json.Compact(&compact, []byte(raw)); err != nil {
		return fmt.Errorf("--param %s requires one JSON value, e.g. %s='\"text\"' or %s=true", key, key, key)
	}
	if g.ExtraBody == nil {
		g.ExtraBody = map[string]json.RawMessage{}
	}
	g.ExtraBody[key] = compact.Bytes()
	return nil
}

// Run 执行一次 sn-llm 调用；json/events 模式下任何失败都以约定格式写出唯一的失败结果。
func Run(ctx context.Context, args []string, stdin *os.File, stdout, stderr io.Writer) (runErr error) {
	o, err := parse(args)
	written := false
	defer func() {
		if runErr == nil || written {
			return
		}
		failure := ai.ErrorInfo(runErr, "startup")
		switch o.mode {
		case "json":
			_ = json.NewEncoder(stdout).Encode(map[string]any{"state": "failed", "error": failure})
		case "events":
			_ = json.NewEncoder(stdout).Encode(ai.Terminal("", "", ai.Usage{}, failure))
		}
	}()
	if err != nil {
		return ai.ErrorInfo(err, "validation")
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
	c, err := config.Load(cwd)
	if err != nil {
		return err
	}
	in, err := readInput(ctx, o, c.CWD, stdin)
	if err != nil {
		// 输入问题属于调用方请求无效，与启动或执行失败区分开。
		return ai.ErrorInfo(err, "validation")
	}
	opts := call.Options{Model: o.model, NoStream: o.noStream, Timeout: o.timeout, IdleTimeout: o.idleTimeout, Attempts: o.attempts}
	if o.mode == "raw" {
		opts.Wire = &ai.Wire{}
	}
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
			opts.Observe = func(o ai.Observation) {
				if err := log.Write(o); err != nil && !warned {
					warned = true
					fmt.Fprintln(stderr, "diagnostics write:", err)
				}
			}
		}
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var emit ai.Emit
	var outputErr error
	encoder := json.NewEncoder(stdout)
	if o.mode == "events" {
		emit = func(e ai.Event) {
			if outputErr == nil {
				if outputErr = encoder.Encode(e); outputErr != nil {
					cancel()
				}
			}
		}
	}
	result, err := call.Run(runCtx, c, in, opts, emit)
	if outputErr != nil {
		return outputErr
	}
	switch o.mode {
	case "json":
		if err != nil {
			return err
		}
		written = true
		return encoder.Encode(result)
	case "events":
		written = true
		final := ai.Terminal("", result.Message.StopReason, result.Message.Usage, err)
		if err == nil {
			final.Message = &result.Message
		}
		return errors.Join(err, encoder.Encode(final))
	case "raw":
		// 已发出请求时，即使响应无法解析也输出原始内容，便于排查 Provider 差异。
		if opts.Wire.Request != nil {
			if e := encoder.Encode(opts.Wire); e != nil {
				return errors.Join(err, e)
			}
		}
		return err
	default:
		if err != nil {
			return err
		}
		if _, err = fmt.Fprintln(stdout, result.Message.Text()); err != nil {
			return err
		}
		if result.State == call.StateRequiresAction {
			var names []string
			for _, b := range result.Message.Calls() {
				names = append(names, b.Name)
			}
			return fmt.Errorf("model requested tool calls (%s); use --mode json to receive them", strings.Join(names, ", "))
		}
		return nil
	}
}

// 继承的 stdin 管道不一定支持 SetReadDeadline。用第二条管道唤醒 poll，
// 取消时无需关闭调用方的 stdin，也不会留下阻塞在 Read 的 goroutine。
func readInputBytes(ctx context.Context, f *os.File, limit int) ([]byte, error) {
	wake, signal, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer wake.Close()
	defer signal.Close()
	stop := context.AfterFunc(ctx, func() { signal.Close() })
	defer stop()
	fds := []unix.PollFd{
		{Fd: int32(f.Fd()), Events: unix.POLLIN},
		{Fd: int32(wake.Fd()), Events: unix.POLLIN},
	}
	var data bytes.Buffer
	buf := make([]byte, 32<<10)
	for data.Len() <= limit {
		_, err := unix.Poll(fds, -1)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return nil, err
		}
		n, err := f.Read(buf[:min(len(buf), limit+1-data.Len())])
		data.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return data.Bytes(), nil
}

func readInput(ctx context.Context, o options, cwd string, stdin *os.File) (call.Input, error) {
	if o.requestFile != "" {
		return readRequestFile(ctx, o.requestFile, cwd, stdin)
	}
	in := call.Input{Options: o.generation}
	var err error
	if in.System, err = promptarg.Text(o.system, cwd); err != nil {
		return in, err
	}
	var prompts []string
	for _, p := range o.prompts {
		if p, err = promptarg.Text(p, cwd); err != nil {
			return in, err
		}
		prompts = append(prompts, p)
	}
	prompt := strings.Join(prompts, " ")
	if !term.IsTerminal(int(stdin.Fd())) {
		b, err := readInputBytes(ctx, stdin, 4<<20)
		if err != nil {
			return in, err
		}
		if len(b) > 4<<20 {
			return in, fmt.Errorf("stdin exceeds 4 MiB")
		}
		if len(b) > 0 {
			if prompt != "" {
				prompt += "\n\n"
			}
			prompt += string(b)
		}
	}
	var content []ai.Block
	if strings.TrimSpace(prompt) != "" {
		content = append(content, ai.Block{Type: "text", Text: prompt})
	}
	for _, path := range o.images {
		block, err := readImage(path, cwd)
		if err != nil {
			return in, err
		}
		content = append(content, block)
	}
	if len(content) == 0 {
		return in, fmt.Errorf("a prompt or --image is required")
	}
	in.Messages = []ai.Message{{Role: "user", Content: content, Timestamp: time.Now().UnixMilli()}}
	return in, nil
}

// readRequestFile 严格解码请求文件：未知字段和尾随内容都视为错误，避免拼写错误被静默忽略。
func readRequestFile(ctx context.Context, path, cwd string, stdin *os.File) (call.Input, error) {
	var in call.Input
	reader := stdin
	if path != "-" {
		path = config.ExpandPath(path)
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		f, err := os.Open(path)
		if err != nil {
			return in, err
		}
		defer f.Close()
		reader = f
	}
	b, err := readInputBytes(ctx, reader, maxRequestBytes)
	if err != nil {
		return in, err
	}
	if len(b) > maxRequestBytes {
		return in, fmt.Errorf("request file exceeds %d MiB", maxRequestBytes>>20)
	}
	if err := decodeRequest(b, &in); err != nil {
		return in, fmt.Errorf("request file: %w", err)
	}
	return in, nil
}

func decodeRequest(data []byte, in *call.Input) error {
	// 会话读取允许额外字段。这里复用消息字段定义，跳过宽松的 Message.UnmarshalJSON。
	type fields ai.Message
	var request struct {
		*call.Input
		Messages []struct {
			fields
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	request.Input = in
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return err
	}
	if decoder.Decode(new(json.RawMessage)) != io.EOF {
		return fmt.Errorf("unexpected data after the JSON object")
	}
	for i, m := range request.Messages {
		msg := ai.Message(m.fields)
		if len(m.Content) > 0 && m.Content[0] == '"' {
			var text string
			if err := json.Unmarshal(m.Content, &text); err != nil {
				return fmt.Errorf("message %d: %w", i+1, err)
			}
			msg.Content = []ai.Block{{Type: "text", Text: text}}
		} else {
			content := json.NewDecoder(bytes.NewReader(m.Content))
			content.DisallowUnknownFields()
			if err := content.Decode(&msg.Content); err != nil {
				return fmt.Errorf("message %d: %w", i+1, err)
			}
		}
		in.Messages = append(in.Messages, msg)
	}
	return nil
}

func readImage(path, cwd string) (ai.Block, error) {
	path = config.ExpandPath(path)
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return ai.Block{}, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxImageBytes+1))
	if err != nil {
		return ai.Block{}, err
	}
	if len(b) > maxImageBytes {
		return ai.Block{}, fmt.Errorf("image exceeds 20 MiB: %s", path)
	}
	// 以内容判断类型，不信任扩展名。
	mimeType := http.DetectContentType(b)
	switch mimeType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return ai.Block{}, fmt.Errorf("unsupported image type %s: %s", mimeType, path)
	}
	return ai.Block{Type: "image", MimeType: mimeType, Data: base64.StdEncoding.EncodeToString(b)}, nil
}
