package agent

import (
	"errors"
	"fmt"
	"strings"

	"github.com/yy003x/sn-code/internal/infrastructure/config"
	"github.com/yy003x/sn-code/internal/infrastructure/session"
)

// Options 是入口传给 Open 的装配参数；空值表示沿用会话记录或用户设置。
type Options struct {
	// Path 是要恢复的会话文件；为空时新建会话。
	Path string
	// Persist 只决定新建会话是否落盘，恢复的会话总是继续写入原文件。
	Persist bool
	// Model 与 Thinking 是入口的显式选择，优先于会话记录。
	Model    string
	Thinking string
	NoSkills bool
}

// Open 新建或恢复当前目录的会话并装配 AgentSession。CLI、TUI 与 ACP 共用这套规则，
// 模型和思考级别依次取显式参数、会话记录、用户设置，避免各入口恢复出不同状态。
func Open(c *config.Config, o Options) (*Session, error) {
	store := session.New(c.Dir, c.CWD, o.Persist)
	if o.Path != "" {
		var err error
		if store, err = resume(o.Path, c.CWD); err != nil {
			return nil, err
		}
	}
	selector := o.Model
	if selector == "" {
		selector = store.Model()
	}
	model, err := c.Select(selector)
	if err != nil {
		return nil, errors.Join(err, store.Close())
	}
	s, err := New(c, model, store, o.NoSkills)
	if err != nil {
		return nil, errors.Join(err, store.Close())
	}
	s.Thinking = o.Thinking
	if s.Thinking == "" {
		s.Thinking = thinking(store, c.Settings.Thinking)
	}
	return s, nil
}

// Find 在当前目录的会话中查找 ref 对应的会话文件，ref 为空时取最近更新的会话。
// ID 或名称完全相同者优先，没有完全匹配时才接受唯一前缀，便于命令行输入缩写。
// 损坏的会话文件不阻断查找，作为 issues 交给入口提示。
func Find(c *config.Config, ref string) (string, []session.Issue, error) {
	scan, err := session.Scan(c.Dir, c.CWD)
	if err != nil {
		return "", nil, err
	}
	if ref == "" {
		if len(scan.Sessions) == 0 {
			return "", scan.Issues, fmt.Errorf("no sessions for %s", c.CWD)
		}
		return scan.Sessions[0].Path, scan.Issues, nil
	}
	matches := paths(scan.Sessions, func(s session.Info) bool { return s.ID == ref || s.Name == ref })
	if len(matches) == 0 {
		matches = paths(scan.Sessions, func(s session.Info) bool {
			return strings.HasPrefix(s.ID, ref) || (s.Name != "" && strings.HasPrefix(s.Name, ref))
		})
	}
	if len(matches) != 1 {
		return "", scan.Issues, fmt.Errorf("session %q matched %d sessions", ref, len(matches))
	}
	return matches[0], scan.Issues, nil
}

func paths(list []session.Info, keep func(session.Info) bool) []string {
	var result []string
	for _, s := range list {
		if keep(s) {
			result = append(result, s.Path)
		}
	}
	return result
}

// resume 打开会话文件并拒绝其他目录的会话。编辑器经 ACP 写入的是解析符号链接后的路径，
// 因此按同一目录而非字符串比较，否则终端在链接路径下列得出却恢复不了。
func resume(path, cwd string) (*session.Store, error) {
	store, err := session.Resume(path)
	if err != nil {
		return nil, err
	}
	if !session.SameDirectory(store.Header.CWD, cwd) {
		return nil, errors.Join(fmt.Errorf("session belongs to %s; run sn-code in that directory", store.Header.CWD), store.Close())
	}
	return store, nil
}

// thinking 返回会话链上最近一次记录的思考级别，没有记录时使用 fallback。
func thinking(store *session.Store, fallback string) string {
	chain := store.Chain()
	for i := len(chain) - 1; i >= 0; i-- {
		if chain[i].Type == "thinking_level_change" {
			return chain[i].Thinking
		}
	}
	return fallback
}
