package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yy003x/sn-code/internal/ai"
	"github.com/yy003x/sn-code/internal/auth"
	"github.com/yy003x/sn-code/internal/config"
	"github.com/yy003x/sn-code/internal/resources"
	"github.com/yy003x/sn-code/internal/session"
	"github.com/yy003x/sn-code/internal/tools"
)

type Session struct {
	Config       *config.Config
	Model        ai.Model
	Store        *session.Store
	Tools        *tools.Registry
	Resources    *resources.Resources
	Client       *ai.Client
	Thinking     string
	CustomPrompt string
	AppendPrompt string
	MaxTokens    int
	MaxTurns     int
	MaxToolCalls int
	Timeout      time.Duration
	NoSkills     bool
	mu           sync.Mutex
}

func New(c *config.Config, model ai.Model, store *session.Store, noSkills bool) (*Session, error) {
	r, err := resources.Load(c, noSkills)
	if err != nil {
		return nil, err
	}
	t, err := tools.New(c.CWD, filepath.Join(c.Dir, "tool-output"))
	if err != nil {
		return nil, err
	}
	authStore := auth.Store{Dir: c.Dir}
	return &Session{Config: c, Model: model, Store: store, Resources: r, Tools: t, Client: &ai.Client{Credentials: authStore.Resolve, ResolveHeader: config.ResolveValue}, Thinking: c.Settings.Thinking, MaxTurns: 64, MaxToolCalls: 100, Timeout: 30 * time.Minute, NoSkills: noSkills}, nil
}

func (s *Session) request(messages []ai.Message) ai.Request {
	return ai.Request{Model: s.Model, System: s.Resources.System(s.Config.CWD, s.CustomPrompt, s.AppendPrompt), Messages: messages, Tools: s.Tools.Definitions(), Thinking: s.Thinking, MaxTokens: s.MaxTokens, SessionID: s.Store.Header.ID}
}

func (s *Session) Run(ctx context.Context, input string, emit ai.Emit) (final ai.Message, runErr error) {
	return s.RunInteractive(ctx, input, emit, nil)
}

// RunInteractive 在模型轮次边界接收追加的输入，共用任务预算。
func (s *Session) RunInteractive(ctx context.Context, input string, emit ai.Emit, steering <-chan string) (final ai.Message, runErr error) {
	if !s.mu.TryLock() {
		return ai.Message{}, fmt.Errorf("agent session is busy")
	}
	defer s.mu.Unlock()
	if s.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.Timeout)
		defer cancel()
	}
	var usage ai.Usage
	sink := emit
	emit = func(e ai.Event) {
		if e.Type == "message_end" && e.Message != nil && e.Message.Role == "assistant" {
			usage.Add(e.Message.Usage)
		}
		if e.Usage != nil {
			usage.Add(*e.Usage)
		}
		sink.Send(e)
	}
	emit.Send(ai.Event{Type: "agent_start"})
	defer func() {
		emit.Send(ai.Event{Type: "agent_end"})
		emit.Send(ai.Terminal(s.Store.Header.ID, final.StopReason, usage, runErr))
	}()
	if strings.TrimSpace(input) == "" {
		return ai.Message{}, fmt.Errorf("prompt is empty")
	}
	if _, _, err := s.Client.Credentials(ctx, s.Model); err != nil {
		return ai.Message{}, ai.ErrorInfo(err, "authentication")
	}
	prompt, err := s.Resources.Expand(input)
	if err != nil {
		return ai.Message{}, err
	}
	if err = s.reconcile(); err != nil {
		return ai.Message{}, err
	}
	if s.Store.Model() != s.Model.Selector() {
		if err = s.Store.Append(session.Entry{Type: "model_change", Provider: s.Model.Provider, ModelID: s.Model.ID}); err != nil {
			return ai.Message{}, err
		}
	}
	user := ai.Text("user", prompt)
	if err = s.Store.AddMessage(user); err != nil {
		return ai.Message{}, err
	}
	emit.Send(ai.Event{Type: "message_end", Message: &user})
	toolCalls := 0
	maxTools := s.MaxToolCalls
	if maxTools <= 0 {
		maxTools = 100
	}
	for turn := 0; turn < s.MaxTurns; turn++ {
		if err = ctx.Err(); err != nil {
			return ai.Message{}, err
		}
		for len(steering) > 0 {
			next := ai.Text("user", <-steering)
			if err = s.Store.AddMessage(next); err != nil {
				return ai.Message{}, err
			}
			emit.Send(ai.Event{Type: "message_end", Message: &next})
		}
		messages := s.Store.Messages()
		reserve := s.Config.Settings.Compaction.ReserveTokens
		if reserve <= 0 {
			reserve = 16384
		}
		reserve = min(reserve, s.Model.ContextWindow/3)
		output := s.MaxTokens
		if output <= 0 {
			output = min(s.Model.MaxTokens, 8192)
		}
		reserve = max(reserve, output)
		enabled := s.Config.Settings.Compaction.Enabled == nil || *s.Config.Settings.Compaction.Enabled
		if requestEstimate(s.request(messages)) > s.Model.ContextWindow-reserve {
			if !enabled {
				return ai.Message{}, fmt.Errorf("context is full; use /compact or /new")
			}
			if err = s.compact(ctx, "", emit); err != nil {
				return ai.Message{}, fmt.Errorf("automatic compaction: %w", err)
			}
			messages = s.Store.Messages()
		}
		if requestEstimate(s.request(messages)) > s.Model.ContextWindow-reserve {
			return ai.Message{}, &ai.Error{Code: "context_full", Phase: "agent", Message: "context still exceeds the input budget after compaction; reduce tools/system prompt or start a new session"}
		}
		answer, err := s.Client.Complete(ctx, s.request(messages), emit)
		if err != nil {
			// 失败流也可能已报告用量；它不会发出 message_end，需单独计入已知用量。
			usage.Add(answer.Usage)
			return answer, err
		}
		if err = s.Store.AddMessage(answer); err != nil {
			return answer, err
		}
		if answer.StopReason == "length" {
			return answer, fmt.Errorf("model output reached its token limit; no tools from the incomplete response were executed; use --max-tokens or continue explicitly")
		}
		calls := answer.Calls()
		if len(calls) == 0 {
			if len(steering) > 0 {
				continue
			}
			if strings.TrimSpace(answer.Text()) == "" {
				return answer, fmt.Errorf("model returned no final text or tool calls")
			}
			return answer, nil
		}
		for _, call := range calls {
			if toolCalls >= maxTools {
				return answer, &ai.Error{Code: "tool_budget_exceeded", Phase: "agent", Message: fmt.Sprintf("tool call budget of %d reached; inspect state before explicitly continuing", maxTools)}
			}
			toolCalls++
			emit.Send(ai.Event{Type: "tool_execution_start", ToolCallID: call.ID, ToolName: call.Name, Arguments: call.Arguments})
			result := s.Tools.Run(ctx, call)
			if err = s.Store.AddMessage(result); err != nil {
				return answer, err
			}
			emit.Send(ai.Event{Type: "tool_execution_end", ToolCallID: call.ID, ToolName: call.Name, Message: &result})
		}
		if err = ctx.Err(); err != nil {
			return answer, err
		}
	}
	return ai.Message{}, &ai.Error{Code: "turn_budget_exceeded", Phase: "agent", Message: fmt.Sprintf("agent reached %d model turns; resume explicitly to continue", s.MaxTurns)}
}

// 崩溃后无法判断未落盘的工具是否已产生副作用，因此只补齐失败结果，不自动重放。
func (s *Session) reconcile() error {
	var pending []ai.Block
	for _, m := range s.Store.Messages() {
		if m.Role == "assistant" {
			pending = append(pending, m.Calls()...)
		}
		if m.Role == "toolResult" {
			for i, c := range pending {
				if c.ID == m.ToolCallID {
					pending = append(pending[:i], pending[i+1:]...)
					break
				}
			}
		}
	}
	for _, call := range pending {
		m := ai.Text("toolResult", "Previous turn was interrupted and this tool result is unavailable. The operation may have had effects. Inspect actual state before retrying.")
		m.ToolCallID = call.ID
		m.ToolName = call.Name
		m.IsError = true
		if err := s.Store.AddMessage(m); err != nil {
			return err
		}
	}
	return nil
}

func (s *Session) Compact(ctx context.Context, instructions string, emit ai.Emit) error {
	if !s.mu.TryLock() {
		return fmt.Errorf("agent session is busy")
	}
	defer s.mu.Unlock()
	if s.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.Timeout)
		defer cancel()
	}
	if err := s.reconcile(); err != nil {
		return err
	}
	return s.compact(ctx, instructions, emit)
}

func (s *Session) compact(ctx context.Context, instructions string, emit ai.Emit) error {
	chain := s.Store.Chain()
	messages := s.Store.Messages()
	if len(messages) < 3 {
		return fmt.Errorf("not enough conversation to compact")
	}
	keep := s.Config.Settings.Compaction.KeepRecentTokens
	if keep <= 0 {
		keep = 20000
	}
	keep = min(keep, max(1024, s.Model.ContextWindow/4))
	// 仅在 user/assistant 边界切开；长单轮任务也保留完整工具调用与结果。
	cut := len(chain)
	tokens := 0
	userTurns := 0
	for i := len(chain) - 1; i >= 0; i-- {
		e := chain[i]
		if e.Type != "message" || e.Message == nil {
			continue
		}
		tokens += estimate([]ai.Message{*e.Message})
		if tokens >= keep && e.Message.Role == "assistant" {
			cut = i
			break
		}
		if e.Message.Role == "user" {
			if cut == len(chain) {
				cut = i
			}
			userTurns++
			if tokens >= keep {
				cut = i
				break
			}
			if userTurns >= 2 {
				break
			}
		}
	}
	if cut <= 1 {
		for i := len(chain) - 1; i > 1; i-- {
			if chain[i].Message != nil && chain[i].Message.Role == "assistant" {
				cut = i
				break
			}
		}
	}
	if cut == 0 || cut == len(chain) {
		return fmt.Errorf("no complete earlier turn available to compact; start a new session or shorten the current task")
	}
	firstKept := chain[cut].ID
	var old []ai.Message
	previous := ""
	start := 0
	for i := cut - 1; i >= 0; i-- {
		if chain[i].Type == "compaction" {
			previous = chain[i].Summary
			start = i + 1
			if chain[i].FirstKeptEntryID != "" {
				for j := 0; j < i; j++ {
					if chain[j].ID == chain[i].FirstKeptEntryID {
						start = j
						break
					}
				}
			}
			break
		}
	}
	for _, e := range chain[start:cut] {
		if e.Type == "message" && e.Message != nil {
			old = append(old, *e.Message)
		}
	}
	if len(old) == 0 {
		return fmt.Errorf("no earlier messages to compact")
	}
	emit.Send(ai.Event{Type: "compaction_start"})
	summary, err := s.summarize(ctx, old, previous, instructions, emit)
	if err != nil {
		return err
	}
	if err = s.Store.Append(session.Entry{Type: "compaction", Summary: summary, FirstKeptEntryID: firstKept, TokensBefore: estimate(messages)}); err != nil {
		return err
	}
	emit.Send(ai.Event{Type: "compaction_end", Text: summary})
	return nil
}

func estimate(messages []ai.Message) int {
	total := 0
	for _, m := range messages {
		total += 16
		for _, b := range m.Content {
			if b.Type == "image" {
				total += 1600
			} else {
				total += (len(b.Text)+len(b.Thinking)+len(b.Arguments)+len(b.Signature))/3 + 8
			}
		}
	}
	return total
}

func (s *Session) Select(selector string, save bool) error {
	if !s.mu.TryLock() {
		return fmt.Errorf("agent session is busy")
	}
	defer s.mu.Unlock()
	m, err := s.Config.Select(selector)
	if err != nil {
		return err
	}
	if save {
		if err = s.Config.SaveModel(m); err != nil {
			return err
		}
	}
	if err = s.Store.Append(session.Entry{Type: "model_change", Provider: m.Provider, ModelID: m.ID}); err != nil {
		return err
	}
	s.Model = m
	return nil
}

func (s *Session) Fresh() error {
	if !s.mu.TryLock() {
		return fmt.Errorf("agent session is busy")
	}
	defer s.mu.Unlock()
	persist := s.Store.Path != ""
	if err := s.Store.Close(); err != nil {
		return err
	}
	s.Store = session.New(s.Config.Dir, s.Config.CWD, persist)
	return nil
}

func (s *Session) Resume(path string) error {
	if !s.mu.TryLock() {
		return fmt.Errorf("agent session is busy")
	}
	defer s.mu.Unlock()
	if filepath.Clean(path) == filepath.Clean(s.Store.Path) {
		return nil
	}
	next, err := session.Resume(path)
	if err != nil {
		return err
	}
	if next.Header.CWD != s.Config.CWD {
		next.Close()
		return fmt.Errorf("session belongs to %s; run sn-code there", next.Header.CWD)
	}
	m := s.Model
	if selector := next.Model(); selector != "" {
		m, err = s.Config.Select(selector)
		if err != nil {
			next.Close()
			return err
		}
	}
	if err = s.Store.Close(); err != nil {
		next.Close()
		return err
	}
	s.Store = next
	s.Model = m
	s.Thinking = s.Config.Settings.Thinking
	chain := next.Chain()
	for i := len(chain) - 1; i >= 0; i-- {
		if chain[i].Type == "thinking_level_change" {
			s.Thinking = chain[i].Thinking
			break
		}
	}
	return nil
}

func (s *Session) Reload() error {
	if !s.mu.TryLock() {
		return fmt.Errorf("agent session is busy")
	}
	defer s.mu.Unlock()
	c, err := config.Load(s.Config.CWD)
	if err != nil {
		return err
	}
	r, err := resources.Load(c, s.NoSkills)
	if err != nil {
		return err
	}
	m, err := c.Select(s.Model.Selector())
	if err != nil {
		return err
	}
	s.Config = c
	s.Resources = r
	s.Model = m
	return nil
}
