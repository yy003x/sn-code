package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"unicode"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/yy003x/sn-code/internal/agent"
	"github.com/yy003x/sn-code/internal/ai"
	"github.com/yy003x/sn-code/internal/auth"
	"github.com/yy003x/sn-code/internal/config"
	"github.com/yy003x/sn-code/internal/session"
	"github.com/yy003x/sn-code/internal/tools"
)

var accent = lipgloss.NewStyle().Foreground(lipgloss.Color("75"))
var muted = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
var failure = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))

type choice struct{ label, value string }
type taskDone struct{ err error }
type permissionRequest struct {
	info  tools.Permission
	reply chan bool
}
type model struct {
	steering       chan string
	approved       map[string]bool
	ctx            context.Context
	agent          *agent.Session
	input          textarea.Model
	view           viewport.Model
	width, height  int
	transcript     strings.Builder
	busy, quitting bool
	cancel         context.CancelFunc
	events         chan tea.Msg
	status         string
	initial        string
	choices        []choice
	selector       string
	selected       int
	history        []string
	historyIndex   int
	mcpNames       []string
	lastRole       string
	workers        sync.WaitGroup
	permission     *permissionRequest
}

func Run(ctx context.Context, a *agent.Session, prompt string, mcpNames []string, pickSession bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	input := textarea.New()
	input.Placeholder = "输入任务，或 /help 查看命令"
	input.ShowLineNumbers = false
	input.Prompt = "› "
	input.CharLimit = 1024 * 1024
	input.SetHeight(4)
	input.SetWidth(80)
	input.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("alt+enter", "ctrl+j"))
	input.Focus()
	m := &model{ctx: ctx, agent: a, input: input, view: viewport.New(80, 16), width: 80, height: 24, initial: prompt, mcpNames: mcpNames, status: "就绪"}
	m.restoreTranscript()
	if pickSession {
		m.submit("/resume")
	}
	m.approved = make(map[string]bool)
	a.Tools.Confirm = func(ctx context.Context, info tools.Permission) bool {
		r := permissionRequest{info, make(chan bool, 1)}
		select {
		case m.events <- r:
		case <-ctx.Done():
			return false
		}
		select {
		case allowed := <-r.reply:
			return allowed
		case <-ctx.Done():
			return false
		}
	}
	defer func() { a.Tools.Confirm = nil }()
	for _, warning := range a.Resources.Warnings {
		m.line("提示", warning)
	}
	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithContext(ctx))
	_, err := p.Run()
	cancel()
	if m.cancel != nil {
		m.cancel()
	}
	m.workers.Wait()
	return err
}

func (m *model) Init() tea.Cmd {
	if m.initial != "" {
		prompt := m.initial
		m.initial = ""
		return tea.Batch(textarea.Blink, m.prompt(prompt))
	}
	return textarea.Blink
}

func safe(s string) string {
	s = ansi.Strip(s)
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}

func (m *model) refresh(follow bool) {
	text := m.transcript.String()
	if len(text) > 2<<20 {
		text = "[较早的显示内容已省略；完整记录保留在会话文件]\n" + strings.ToValidUTF8(text[len(text)-(2<<20):], "")
		m.transcript.Reset()
		m.transcript.WriteString(text)
	}
	m.view.SetContent(ansi.Hardwrap(text, max(10, m.width-2), true))
	if follow {
		m.view.GotoBottom()
	}
}

func (m *model) line(role, text string) {
	fmt.Fprintf(&m.transcript, "\n%s\n%s\n", safe(role), safe(text))
	m.refresh(true)
}
func (m *model) restoreTranscript() {
	m.transcript.Reset()
	for _, message := range m.agent.Store.Messages() {
		if message.Role == "user" {
			m.line("你", message.Text())
		} else if message.Role == "assistant" && message.Text() != "" {
			m.line("sn-code", message.Text())
		}
	}
	m.refresh(true)
}

func waitEvent(events <-chan tea.Msg) tea.Cmd { return func() tea.Msg { return <-events } }

func (m *model) start(label string, work func(context.Context, ai.Emit) error) tea.Cmd {
	ctx, cancel := context.WithCancel(m.ctx)
	m.cancel = cancel
	m.busy = true
	m.status = label
	m.lastRole = ""
	m.events = make(chan tea.Msg, 64)
	events := m.events
	m.workers.Add(1)
	go func() {
		defer m.workers.Done()
		err := work(ctx, func(e ai.Event) {
			select {
			case events <- e:
			case <-m.ctx.Done():
			}
		})
		select {
		case events <- taskDone{err}:
		case <-m.ctx.Done():
		}
		close(events)
	}()
	return waitEvent(events)
}

func (m *model) prompt(text string) tea.Cmd {
	m.line("你", text)
	steering := make(chan string, 32)
	m.steering = steering
	return m.start("模型处理中 · Esc/Ctrl+C 中断", func(ctx context.Context, emit ai.Emit) error {
		_, err := m.agent.RunInteractive(ctx, text, emit, steering)
		return err
	})
}

func (m *model) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := message.(type) {
	case permissionRequest:
		if m.approved[msg.info.Tool] {
			msg.reply <- true
			return m, waitEvent(m.events)
		}
		m.permission = &msg
		m.line("工具授权 · "+msg.info.Tool, msg.info.Reason+"\n"+string(msg.info.Arguments))
		m.status = "y 允许本次 · a 本会话允许此工具 · n 拒绝 · Esc 中断"
		return m, waitEvent(m.events)
	case tea.WindowSizeMsg:
		m.width = max(20, msg.Width)
		m.height = max(12, msg.Height)
		m.input.SetWidth(max(10, m.width-2))
		m.view.Width = m.width - 2
		m.view.Height = max(3, m.height-10)
		m.refresh(true)
		return m, nil
	case taskDone:
		m.permission = nil
		m.busy = false
		m.cancel()
		m.cancel = nil
		m.status = "就绪"
		m.lastRole = ""
		if msg.err != nil {
			m.line("错误", msg.err.Error())
			m.status = "已停止"
		}
		var pending []string
		for len(m.steering) > 0 {
			pending = append(pending, <-m.steering)
		}
		m.steering = nil
		if m.quitting {
			return m, tea.Quit
		}
		if len(pending) > 0 {
			text := strings.Join(pending, "\n\n")
			if msg.err == nil {
				return m, m.prompt(text)
			}
			m.input.SetValue(strings.TrimSpace(text + "\n" + m.input.Value()))
		}
		return m, nil
	case ai.Event:
		switch msg.Type {
		case "text_delta":
			if m.lastRole != "assistant" {
				m.transcript.WriteString("\nsn-code\n")
				m.lastRole = "assistant"
			}
			m.transcript.WriteString(safe(msg.Text))
			m.refresh(m.view.AtBottom())
		case "thinking_delta":
			m.status = "思考中 · Esc 中断"
		case "tool_execution_start":
			m.lastRole = ""
			m.line("工具 · "+msg.ToolName, string(msg.Arguments))
			m.status = "执行 " + msg.ToolName + " · Esc 中断"
		case "tool_execution_end":
			if msg.Message != nil {
				label := "结果"
				if msg.Message.IsError {
					label = "工具错误"
				}
				s := msg.Message.Text()
				if len(s) > 1800 {
					s = strings.ToValidUTF8(s[:1800], "") + "\n[显示已截断，完整结果在会话中]"
				}
				m.line(label, s)
			}
		case "compaction_start":
			m.status = "正在压缩上下文"
		case "compaction_end":
			m.line("上下文", "压缩完成，原始记录已保留")
		case "notice":
			m.line("提示", msg.Text)
		case "message_end":
			if msg.Message != nil && msg.Message.Role == "assistant" {
				u := msg.Message.Usage
				m.status = fmt.Sprintf("输入 %d · 输出 %d · 缓存 %d tokens", u.Input, u.Output, u.CacheRead)
			}
		}
		return m, waitEvent(m.events)
	case tea.KeyMsg:
		if m.permission != nil && (msg.String() == "y" || msg.String() == "a" || msg.String() == "n") {
			if msg.String() == "a" {
				if m.approved == nil {
					m.approved = make(map[string]bool)
				}
				m.approved[m.permission.info.Tool] = true
			}
			m.permission.reply <- msg.String() != "n"
			m.permission = nil
			m.status = "处理中 · Esc 中断"
			return m, nil
		}
		if msg.String() == "ctrl+c" || msg.String() == "esc" {
			if m.busy {
				m.cancel()
				m.status = "正在中断…"
				return m, nil
			}
			if m.selector != "" {
				m.selector = ""
				m.choices = nil
				m.input.Reset()
				return m, nil
			}
			if m.input.Value() != "" {
				m.input.Reset()
				return m, nil
			}
			if msg.String() == "ctrl+c" {
				return m, tea.Quit
			}
			return m, nil
		}
		if msg.String() == "ctrl+d" && m.input.Value() == "" {
			if m.busy {
				m.quitting = true
				m.cancel()
				return m, nil
			}
			return m, tea.Quit
		}
		if msg.String() == "pgup" || msg.String() == "pgdown" {
			var cmd tea.Cmd
			m.view, cmd = m.view.Update(msg)
			return m, cmd
		}
		if m.busy {
			if m.steering != nil && m.permission == nil {
				if msg.String() == "enter" {
					text := strings.TrimSpace(m.input.Value())
					if text != "" {
						select {
						case m.steering <- text:
							m.line("追加输入", text)
							m.input.Reset()
						default:
							m.status = "追加输入已满，请等待当前回合"
						}
					}
					return m, nil
				}
				var cmd tea.Cmd
				m.input, cmd = m.input.Update(msg)
				return m, cmd
			}
			return m, nil
		}
		if m.selector != "" {
			filtered := m.filtered()
			switch msg.String() {
			case "up":
				m.selected = max(0, m.selected-1)
				return m, nil
			case "down":
				m.selected = min(max(0, len(filtered)-1), m.selected+1)
				return m, nil
			case "enter":
				if len(filtered) == 0 {
					return m, nil
				}
				item := filtered[min(m.selected, len(filtered)-1)]
				kind := m.selector
				m.selector = ""
				m.choices = nil
				m.input.Reset()
				if kind == "model" {
					m.result(m.agent.Select(item.value, true))
					m.line("模型", m.agent.Model.Selector())
				} else {
					if err := m.agent.Resume(item.value); err != nil {
						m.result(err)
					} else {
						m.restoreTranscript()
						clear(m.approved)
						m.line("会话", m.agent.Store.Header.ID)
					}
				}
				return m, nil
			}
			m.selected = 0
		} else {
			switch msg.String() {
			case "enter":
				input := strings.TrimSpace(m.input.Value())
				if input == "" {
					return m, nil
				}
				m.input.Reset()
				m.history = append(m.history, input)
				m.historyIndex = len(m.history)
				return m, m.submit(input)
			case "up":
				if !strings.Contains(m.input.Value(), "\n") && len(m.history) > 0 {
					m.historyIndex = max(0, m.historyIndex-1)
					m.input.SetValue(m.history[m.historyIndex])
					return m, nil
				}
			case "down":
				if !strings.Contains(m.input.Value(), "\n") && m.historyIndex < len(m.history) {
					m.historyIndex++
					if m.historyIndex == len(m.history) {
						m.input.Reset()
					} else {
						m.input.SetValue(m.history[m.historyIndex])
					}
					return m, nil
				}
			case "tab":
				value := m.input.Value()
				if strings.HasPrefix(value, "/") {
					var candidates []string
					for _, command := range commandNames {
						if strings.HasPrefix(command, value) {
							candidates = append(candidates, command)
						}
					}
					if len(candidates) == 1 {
						m.input.SetValue(candidates[0] + " ")
					} else if len(candidates) > 1 {
						m.line("命令", strings.Join(candidates, "  "))
					}
					return m, nil
				}
			}
		}
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(message)
	return m, cmd
}

func (m *model) result(err error) {
	if err != nil {
		m.line("错误", err.Error())
	}
}
func (m *model) filtered() []choice {
	q := strings.ToLower(strings.TrimSpace(m.input.Value()))
	var out []choice
	for _, c := range m.choices {
		if strings.Contains(strings.ToLower(c.label), q) {
			out = append(out, c)
		}
	}
	return out
}

var commandNames = []string{"/help", "/model", "/new", "/resume", "/compact", "/thinking", "/settings", "/tools", "/skills", "/mcp", "/login", "/logout", "/session", "/name", "/tree", "/branch", "/reload", "/clear", "/quit"}

const help = `/model [provider/id] 选择模型（无参数打开可搜索列表）
/new 新会话 · /resume 恢复当前目录的会话
/compact [要求] 压缩上下文 · /thinking off|low|medium|high|xhigh|max
/skills 查看 Skills · /skill:name [任务] 调用 Skill
/tools 查看工具 · /mcp 查看已连接服务器
/login [openai-codex] [--device] 登录 ChatGPT
/login <provider> <ENV_NAME> 保存 API key 的环境变量引用
/logout <provider> 删除本产品凭据
/settings 查看配置 · /session 查看当前会话
/name <名称> 命名 · /tree 查看条目 · /branch <entry-id> 从条目继续
/reload 重读模型、Skills 和项目指令 · /clear 清屏 · /quit 退出

Enter 发送 · Alt+Enter/Ctrl+J 换行 · Tab 补全命令
↑↓ 输入历史 · PgUp/PgDn 滚动 · Esc/Ctrl+C 中断 · Ctrl+D 退出`

func (m *model) submit(input string) tea.Cmd {
	if cmd, ok := strings.CutPrefix(input, "!"); ok {
		if strings.TrimSpace(cmd) == "" {
			return nil
		}
		m.line("命令", cmd)
		return m.start("执行 shell · Esc 中断", func(ctx context.Context, emit ai.Emit) error {
			args, err := json.Marshal(map[string]string{"command": cmd})
			if err != nil {
				return err
			}
			result := m.agent.Tools.Run(ctx, ai.Block{ID: session.ID(), Name: "bash", Arguments: args})
			emit.Send(ai.Event{Type: "notice", Text: result.Text()})
			if err := m.agent.Store.AddMessage(ai.Text("user", fmt.Sprintf("I ran this command:\n$ %s\n%s", cmd, result.Text()))); err != nil {
				return err
			}
			if result.IsError {
				return fmt.Errorf("shell command failed")
			}
			return nil
		})
	}
	if !strings.HasPrefix(input, "/") || strings.HasPrefix(input, "/skill:") {
		return m.prompt(input)
	}
	command, args, _ := strings.Cut(input, " ")
	args = strings.TrimSpace(args)
	switch command {
	case "/help":
		m.line("帮助", help)
	case "/quit", "/exit":
		return tea.Quit
	case "/clear":
		m.transcript.Reset()
		m.refresh(true)
	case "/model":
		if args != "" {
			m.result(m.agent.Select(args, true))
			m.line("模型", m.agent.Model.Selector())
			break
		}
		m.selector = "model"
		m.selected = 0
		m.input.Reset()
		m.choices = nil
		for _, model := range m.agent.Config.Models {
			m.choices = append(m.choices, choice{model.Selector() + " · " + model.Name, model.Selector()})
		}
	case "/new":
		if err := m.agent.Fresh(); err != nil {
			m.result(err)
		} else {
			m.transcript.Reset()
			clear(m.approved)
			m.line("会话", "已新建")
		}
	case "/resume":
		if args != "" {
			if err := m.agent.Resume(args); err != nil {
				m.result(err)
			} else {
				clear(m.approved)
				m.restoreTranscript()
			}
			break
		}
		scan, err := session.Scan(m.agent.Config.Dir, m.agent.Config.CWD)
		if err != nil {
			m.result(err)
			break
		}
		for _, issue := range scan.Issues {
			m.line("会话警告", issue.Path+": "+issue.Error)
		}
		list := scan.Sessions
		if len(list) == 0 {
			m.line("会话", "当前目录没有历史会话")
			break
		}
		m.selector = "resume"
		m.selected = 0
		m.choices = nil
		for _, s := range list {
			label := s.Name
			if label == "" {
				label = s.Preview
			}
			m.choices = append(m.choices, choice{s.Updated.Local().Format("01-02 15:04") + " · " + label, s.Path})
		}
	case "/compact":
		return m.start("正在压缩上下文", func(ctx context.Context, emit ai.Emit) error { return m.agent.Compact(ctx, args, emit) })
	case "/thinking":
		if !ai.ValidThinking(args) {
			m.line("错误", "使用 off|minimal|low|medium|high|xhigh|max")
			break
		}
		if err := m.agent.Store.Append(session.Entry{Type: "thinking_level_change", Thinking: args}); err != nil {
			m.result(err)
		} else {
			m.agent.Thinking = args
			m.line("思考强度", args)
		}
	case "/settings":
		m.line("配置", fmt.Sprintf("目录: %s\n模型: %s\n思考强度: %s\n用 /model、/thinking 修改当前选项；settings.json 配置压缩与 Skills。", m.agent.Config.Dir, m.agent.Model.Selector(), m.agent.Thinking))
	case "/tools":
		var names []string
		for _, t := range m.agent.Tools.Definitions() {
			names = append(names, t.Name+" — "+t.Description)
		}
		m.line("工具", strings.Join(names, "\n"))
	case "/skills":
		var names []string
		for _, s := range m.agent.Resources.Skills {
			names = append(names, "/skill:"+s.Name+" — "+s.Description)
		}
		m.line("Skills", strings.Join(names, "\n"))
	case "/mcp":
		m.line("MCP", fmt.Sprintf("已连接: %s\n配置: %s/mcp.json 和项目 .sn/agents/mcp.json\n修改 MCP 配置后重新启动 sn-code。", strings.Join(m.mcpNames, ", "), m.agent.Config.Dir))
	case "/session":
		m.line("会话", m.agent.Store.Header.ID+"\n"+m.agent.Store.Path)
	case "/name":
		if args == "" {
			m.line("错误", "用法: /name 名称")
		} else {
			m.result(m.agent.Store.Append(session.Entry{Type: "session_info", Name: args}))
		}
	case "/tree":
		var lines []string
		for _, e := range m.agent.Store.Chain() {
			label := e.Type
			if e.Message != nil {
				label = e.Message.Role + " " + e.Message.Text()
				if len(label) > 100 {
					label = strings.ToValidUTF8(label[:100], "")
				}
			}
			lines = append(lines, e.ID+" "+label)
		}
		m.line("当前分支条目", strings.Join(lines, "\n"))
	case "/branch":
		if err := m.agent.Store.Branch(args); err != nil {
			m.result(err)
		} else {
			m.restoreTranscript()
		}
	case "/reload":
		m.result(m.agent.Reload())
		for _, w := range m.agent.Resources.Warnings {
			m.line("提示", w)
		}
	case "/login":
		parts := strings.Fields(args)
		provider := "openai-codex"
		if len(parts) > 0 {
			provider = parts[0]
		}
		store := auth.Store{Dir: m.agent.Config.Dir}
		if provider == "openai-codex" {
			method := "browser"
			if len(parts) > 1 && parts[1] == "--device" {
				method = "device"
			}
			return m.start("等待登录 · Esc 取消", func(ctx context.Context, emit ai.Emit) error {
				err := store.Login(ctx, method, func(s string) { emit.Send(ai.Event{Type: "notice", Text: s}) })
				if err == nil {
					emit.Send(ai.Event{Type: "notice", Text: "登录完成"})
				}
				return err
			})
		}
		if len(parts) != 2 || !config.ValidEnvName(parts[1]) {
			m.line("错误", "用法: /login provider ENV_NAME；不要在输入框粘贴密钥")
			break
		}
		if os.Getenv(parts[1]) == "" {
			m.line("错误", "该环境变量未设置")
			break
		}
		m.result(store.Set(m.ctx, provider, auth.Credential{Type: "api_key", Key: "${" + parts[1] + "}"}))
	case "/logout":
		if args == "" {
			args = m.agent.Model.Provider
		}
		m.result((auth.Store{Dir: m.agent.Config.Dir}).Logout(m.ctx, args))
	default:
		m.line("错误", "未知命令 "+command+"；输入 /help 查看命令")
	}
	return nil
}

func (m *model) View() string {
	header := accent.Render("sn-code") + "  " + safe(m.agent.Model.Selector()) + "  " + muted.Render(m.agent.Config.CWD+" · "+m.agent.Tools.Mode)
	content := m.view.View()
	if m.selector != "" {
		items := m.filtered()
		var b strings.Builder
		b.WriteString("选择 " + m.selector + " · 输入过滤 · ↑↓ 选择 · Enter 确认 · Esc 返回\n\n")
		start := max(0, m.selected-5)
		end := min(len(items), start+max(1, m.view.Height-3))
		for i := start; i < end; i++ {
			prefix := "  "
			if i == m.selected {
				prefix = "› "
			}
			label := safe(items[i].label)
			if i == m.selected {
				label = accent.Render(label)
			}
			b.WriteString(prefix + ansi.Truncate(label, max(10, m.width-4), "…") + "\n")
		}
		if len(items) == 0 {
			b.WriteString("没有匹配项")
		}
		content = lipgloss.NewStyle().Height(m.view.Height).Render(b.String())
	}
	status := muted.Render(safe(m.status))
	if m.status == "已停止" {
		status = failure.Render(m.status)
	}
	return header + "\n" + muted.Render(strings.Repeat("─", max(10, m.width-2))) + "\n" + content + "\n" + status + "\n" + m.input.View() + "\n" + muted.Render("Enter 发送 · Alt+Enter 换行 · /help · Esc 中断 · PgUp/PgDn 滚动")
}
