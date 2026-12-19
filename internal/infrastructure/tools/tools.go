package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/santhosh-tekuri/jsonschema/v5"
	"github.com/yy003x/sn-code/internal/infrastructure/ai"
	"github.com/yy003x/sn-code/internal/infrastructure/config"
)

const MaxOutput = 50 * 1024

type Handler func(context.Context, json.RawMessage) ([]ai.Block, error)
type entry struct {
	tool   ai.Tool
	schema *jsonschema.Schema
	run    Handler
	policy Policy
}
type Registry struct {
	CWD       string
	OutputDir string
	Mode      string
	Confirm   Confirm
	entries   map[string]entry
}

func New(cwd, outputDir string) (*Registry, error) {
	r := &Registry{CWD: cwd, OutputDir: outputDir, entries: map[string]entry{}}
	definitions := []struct {
		name, description, properties string
		required                      []string
		run                           Handler
	}{
		{"read", "Read a text file or image. Text defaults to 2000 lines / 50 KiB. offset is 1-based; continue reading with offset/limit.", `{"path":{"type":"string"},"offset":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1}}`, []string{"path"}, r.read},
		{"write", "Write complete content to a file, creating parent directories. Read existing files before replacing them.", `{"path":{"type":"string"},"content":{"type":"string"}}`, []string{"path", "content"}, r.write},
		{"edit", "Apply exact replacements against the original file. Supply oldText/newText or an edits array of non-overlapping replacements. Read first; ambiguous matches fail. Preserves BOM and line endings; returns a change preview.", `{"path":{"type":"string"},"oldText":{"type":"string","minLength":1},"newText":{"type":"string"},"edits":{"type":"array","minItems":1,"items":{"type":"object","properties":{"oldText":{"type":"string","minLength":1},"newText":{"type":"string"}},"required":["oldText","newText"],"additionalProperties":false}}}`, []string{"path"}, r.edit},
		{"bash", "Execute a shell command in the working directory. timeout is seconds (default 120). On truncation, full output is saved to a file.", `{"command":{"type":"string","minLength":1},"timeout":{"type":"number","exclusiveMinimum":0,"maximum":3600}}`, []string{"command"}, r.bash},
		{"grep", "Search file contents with a regular expression. Returns file:line:text. Honors Git ignore rules, skips .git and node_modules. Output is bounded.", `{"pattern":{"type":"string"},"path":{"type":"string"},"glob":{"type":"string"},"ignoreCase":{"type":"boolean"},"literal":{"type":"boolean"},"limit":{"type":"integer","minimum":1}}`, []string{"pattern"}, r.grep},
		{"find", "Find paths matching a glob pattern, including **. Honors Git ignore rules, skips .git and node_modules.", `{"pattern":{"type":"string"},"path":{"type":"string"},"limit":{"type":"integer","minimum":1}}`, []string{"pattern"}, r.find},
		{"ls", "List directory entries including hidden files. Directories have a trailing slash.", `{"path":{"type":"string"},"limit":{"type":"integer","minimum":1}}`, nil, r.ls},
	}
	for _, d := range definitions {
		var props any
		if err := json.Unmarshal([]byte(d.properties), &props); err != nil {
			return nil, fmt.Errorf("tool %s schema: %w", d.name, err)
		}
		// 省略空 required 键，避免序列化成 JSON null 破坏 schema。
		shape := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		if d.required != nil {
			shape["required"] = d.required
		}
		schema, err := json.Marshal(shape)
		if err != nil {
			return nil, err
		}
		if d.name == "edit" {
			var shape map[string]any
			_ = json.Unmarshal(schema, &shape)
			shape["oneOf"] = []any{map[string]any{"required": []string{"oldText", "newText"}, "not": map[string]any{"required": []string{"edits"}}}, map[string]any{"required": []string{"edits"}, "not": map[string]any{"anyOf": []any{map[string]any{"required": []string{"oldText"}}, map[string]any{"required": []string{"newText"}}}}}}
			schema, _ = json.Marshal(shape)
		}
		if err := r.Add(ai.Tool{Name: d.name, Description: d.description, Parameters: schema}, d.run); err != nil {
			return nil, err
		}
		e := r.entries[d.name]
		e.policy = builtinPolicy(d.name)
		r.entries[d.name] = e
	}
	return r, nil
}

func (r *Registry) Add(t ai.Tool, run Handler) error {
	if _, exists := r.entries[t.Name]; exists {
		return fmt.Errorf("duplicate tool %s", t.Name)
	}
	c := jsonschema.NewCompiler()
	c.Draft = jsonschema.Draft7
	if err := c.AddResource("schema.json", bytes.NewReader(t.Parameters)); err != nil {
		return err
	}
	s, err := c.Compile("schema.json")
	if err != nil {
		return fmt.Errorf("tool %s schema: %w", t.Name, err)
	}
	r.entries[t.Name] = entry{t, s, run, Policy{"write_external", "high"}}
	return nil
}

func (r *Registry) Definitions() []ai.Tool {
	result := make([]ai.Tool, 0, len(r.entries))
	for _, e := range r.entries {
		result = append(result, e.tool)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

func (r *Registry) Filter(names []string) error {
	keep := map[string]bool{}
	for _, name := range names {
		if _, ok := r.entries[name]; !ok {
			return fmt.Errorf("unknown tool %s", name)
		}
		keep[name] = true
	}
	for name := range r.entries {
		if !keep[name] {
			delete(r.entries, name)
		}
	}
	return nil
}

func (r *Registry) Run(ctx context.Context, call ai.Block) ai.Message {
	result := ai.Message{Role: "toolResult", ToolCallID: call.ID, ToolName: call.Name, Timestamp: time.Now().UnixMilli()}
	e, ok := r.entries[call.Name]
	var err error
	if !ok {
		err = fmt.Errorf("unknown tool %q", call.Name)
	} else {
		var args any
		if err = json.Unmarshal(call.Arguments, &args); err == nil {
			err = e.schema.Validate(args)
		}
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			err = r.authorize(ctx, e, call.ID, call.Arguments)
		}
		if err == nil {
			result.Content, err = e.run(ctx, call.Arguments)
		}
	}
	if err != nil {
		result.IsError = true
		result.Content = append(result.Content, ai.Block{Type: "text", Text: err.Error()})
	}
	return result
}

func (r *Registry) path(path string) string {
	path = config.ExpandPath(path)
	if path == "" {
		return r.CWD
	}
	if !filepath.IsAbs(path) {
		return filepath.Join(r.CWD, path)
	}
	return filepath.Clean(path)
}
func text(s string) []ai.Block { return []ai.Block{{Type: "text", Text: s}} }
func truncate(s string) string {
	if len(s) > MaxOutput {
		return strings.ToValidUTF8(s[:MaxOutput], "") + "\n[output truncated at 50 KiB]"
	}
	return s
}

func (r *Registry) read(ctx context.Context, raw json.RawMessage) ([]ai.Block, error) {
	var a struct {
		Path          string
		Offset, Limit int
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	path := r.path(a.Path)
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("read requires a regular file")
	}
	mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(path)))
	if strings.HasPrefix(mimeType, "image/") {
		if info.Size() > 20<<20 {
			return nil, fmt.Errorf("image exceeds 20 MiB; resize before reading")
		}
		b, err := io.ReadAll(f)
		if err != nil {
			return nil, err
		}
		return []ai.Block{{Type: "image", MimeType: mimeType, Data: base64.StdEncoding.EncodeToString(b)}}, nil
	}
	if a.Offset <= 0 {
		a.Offset = 1
	}
	if a.Limit <= 0 {
		a.Limit = 2000
	}
	reader := newLineReader(f)
	var output strings.Builder
	line := 0
	kept := 0
	truncated := false
	for {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		s, e := reader()
		if e != nil && e != io.EOF {
			return nil, e
		}
		if len(s) == 0 && e == io.EOF {
			break
		}
		line++
		if line >= a.Offset {
			if kept >= a.Limit || output.Len()+len(s) > MaxOutput {
				truncated = true
				break
			}
			output.WriteString(s)
			kept++
		}
		if e == io.EOF {
			break
		}
	}
	if truncated {
		if kept == 0 {
			return nil, fmt.Errorf("line %d exceeds 50 KiB; use bash to inspect a smaller range", line)
		}
		fmt.Fprintf(&output, "\n[showing lines %d-%d; continue with offset=%d]", a.Offset, a.Offset+kept-1, a.Offset+kept)
	}
	return text(output.String()), nil
}

func (r *Registry) write(ctx context.Context, raw json.RawMessage) ([]ai.Block, error) {
	var a struct{ Path, Content string }
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path := r.path(a.Path)
	if err := atomicWrite(ctx, path, []byte(a.Content), nil, false); err != nil {
		return nil, err
	}
	return text(fmt.Sprintf("Wrote %d bytes to %s", len(a.Content), a.Path)), nil
}

func (r *Registry) edit(ctx context.Context, raw json.RawMessage) ([]ai.Block, error) {
	var a struct {
		Path, OldText, NewText string
		Edits                  []replacement
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	path := r.path(a.Path)
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(a.Edits) == 0 {
		a.Edits = []replacement{{a.OldText, a.NewText}}
	}
	next, diff, err := applyEdits(b, a.Edits)
	if err != nil {
		return nil, err
	}
	if err = atomicWrite(ctx, path, next, b, true); err != nil {
		return nil, err
	}
	return text(fmt.Sprintf("Edited %s\n%s", a.Path, diff)), nil
}

type outputBuffer struct {
	mu    sync.Mutex
	data  []byte
	file  *os.File
	dir   string
	err   error
	total int
}

func (w *outputBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.total += len(p)
	if w.file == nil && w.total > MaxOutput && w.err == nil {
		w.err = os.MkdirAll(w.dir, 0700)
		if w.err == nil {
			w.file, w.err = os.CreateTemp(w.dir, "bash-*.log")
		}
		if w.err == nil {
			_, w.err = w.file.Write(w.data)
		}
	}
	if w.file != nil && w.err == nil {
		_, w.err = w.file.Write(p)
	}
	w.data = append(w.data, p...)
	if len(w.data) > MaxOutput {
		w.data = append([]byte(nil), w.data[len(w.data)-MaxOutput:]...)
	}
	return len(p), nil
}

func (r *Registry) bash(ctx context.Context, raw json.RawMessage) ([]ai.Block, error) {
	var a struct {
		Command string
		Timeout float64
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	if a.Timeout <= 0 {
		a.Timeout = 120
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(a.Timeout*float64(time.Second)))
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", a.Command)
	cmd.Dir = r.CWD
	// 取消整个进程组，避免 shell 退出后留下子进程继续写文件。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if err == syscall.ESRCH {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 2 * time.Second
	output := &outputBuffer{dir: r.OutputDir}
	cmd.Stdout = output
	cmd.Stderr = output
	err := cmd.Run()
	if output.file != nil {
		if closeErr := output.file.Close(); output.err == nil {
			output.err = closeErr
		}
	}
	s := strings.ToValidUTF8(string(output.data), "")
	if output.file != nil {
		s = fmt.Sprintf("[last 50 KiB of %d bytes; full output: %s]\n", output.total, output.file.Name()) + s
	}
	if output.err != nil {
		return text(s), fmt.Errorf("saving command output: %w", output.err)
	}
	if ctx.Err() != nil {
		return text(s), ctx.Err()
	}
	if err != nil {
		return text(s), fmt.Errorf("command failed: %w", err)
	}
	return text(s), nil
}

func (r *Registry) ls(ctx context.Context, raw json.RawMessage) ([]ai.Block, error) {
	var a struct {
		Path  string
		Limit int
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	if a.Limit <= 0 {
		a.Limit = 500
	}
	entries, err := os.ReadDir(r.path(a.Path))
	if err != nil {
		return nil, err
	}
	var out strings.Builder
	for i, e := range entries {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		if i >= a.Limit {
			out.WriteString("[entry limit reached]\n")
			break
		}
		out.WriteString(e.Name())
		if e.IsDir() {
			out.WriteByte('/')
		}
		out.WriteByte('\n')
	}
	return text(truncate(out.String())), nil
}

var errLimit = errors.New("result limit reached")

func (r *Registry) find(ctx context.Context, raw json.RawMessage) ([]ai.Block, error) {
	var a struct {
		Pattern, Path string
		Limit         int
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	if a.Limit <= 0 {
		a.Limit = 1000
	}
	root := r.path(a.Path)
	var results []string
	if _, err := doublestar.Match(a.Pattern, ""); err != nil {
		return nil, err
	}
	err := walk(ctx, root, func(path string, e fs.DirEntry) error {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		match, _ := doublestar.Match(a.Pattern, filepath.ToSlash(rel))
		if !match && !strings.Contains(a.Pattern, "/") {
			match, _ = doublestar.Match(a.Pattern, e.Name())
		}
		if match {
			results = append(results, rel)
			if len(results) >= a.Limit {
				return errLimit
			}
		}
		return nil
	})
	if errors.Is(err, errLimit) {
		results = append(results, "[result limit reached]")
		err = nil
	}
	return text(truncate(strings.Join(results, "\n"))), err
}

func (r *Registry) grep(ctx context.Context, raw json.RawMessage) ([]ai.Block, error) {
	var a struct {
		Pattern, Path, Glob string
		IgnoreCase, Literal bool
		Limit               int
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	if a.Limit <= 0 {
		a.Limit = 100
	}
	pattern := a.Pattern
	if a.Literal {
		pattern = regexp.QuoteMeta(pattern)
	}
	if a.IgnoreCase {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	if a.Glob != "" {
		if _, err = doublestar.Match(a.Glob, ""); err != nil {
			return nil, err
		}
	}
	root := r.path(a.Path)
	var results []string
	size := 0
	err = walk(ctx, root, func(path string, e fs.DirEntry) error {
		if !e.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			rel = filepath.Base(path)
		}
		if a.Glob != "" {
			matched, _ := doublestar.Match(a.Glob, filepath.ToSlash(rel))
			if !matched && !strings.Contains(a.Glob, "/") {
				matched, _ = doublestar.Match(a.Glob, e.Name())
			}
			if !matched {
				return nil
			}
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		next := newLineReader(f)
		line := 0
		for {
			if err = ctx.Err(); err != nil {
				return err
			}
			s, e := next()
			if e != nil && e != io.EOF {
				return e
			}
			if s == "" && e == io.EOF {
				break
			}
			line++
			if strings.ContainsRune(s, 0) {
				return nil
			}
			if re.MatchString(s) {
				s = fmt.Sprintf("%s:%d:%s", rel, line, strings.TrimSuffix(s, "\n"))
				results = append(results, s)
				size += len(s)
				if len(results) >= a.Limit || size >= MaxOutput {
					return errLimit
				}
			}
			if e == io.EOF {
				break
			}
		}
		return nil
	})
	if errors.Is(err, errLimit) {
		results = append(results, "[result limit reached]")
		err = nil
	}
	return text(truncate(strings.Join(results, "\n"))), err
}
