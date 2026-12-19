package acp

import (
	"context"
	"errors"
	"fmt"

	"github.com/yy003x/sn-code/internal/application/agent"
	"github.com/yy003x/sn-code/internal/infrastructure/config"
	"github.com/yy003x/sn-code/internal/infrastructure/mcpclient"
	"github.com/yy003x/sn-code/internal/infrastructure/session"
)

// Factory 用与 TUI 相同的会话、模型、工具与用户 MCP 配置装配每个客户端会话。
func Factory(model string) SessionFactory {
	return func(ctx context.Context, cwd, id string) (*agent.Session, func() error, error) {
		c, err := config.Load(cwd)
		if err != nil {
			return nil, nil, err
		}
		if len(c.Settings.Extensions) > 0 || len(c.Settings.Packages) > 0 {
			return nil, nil, fmt.Errorf("unsupported extensions or packages")
		}
		path := ""
		if id != "" {
			// 协议会话 ID 由本服务签发，只按完整 ID 匹配，不接受命令行那样的名称或缩写。
			list, err := session.Scan(c.Dir, cwd)
			if err != nil {
				return nil, nil, err
			}
			for _, entry := range list.Sessions {
				if entry.ID == id {
					if path != "" {
						return nil, nil, fmt.Errorf("ambiguous session id")
					}
					path = entry.Path
				}
			}
			if path == "" {
				return nil, nil, fmt.Errorf("session not found in working directory")
			}
		}
		ag, err := agent.Open(c, agent.Options{Path: path, Persist: true, Model: model})
		if err != nil {
			return nil, nil, err
		}
		manager, err := mcpclient.Connect(ctx, c, ag.Tools, false)
		if err != nil {
			return nil, nil, errors.Join(err, ag.Store.Close())
		}
		closeSession := func() error { return errors.Join(manager.Close(), ag.Store.Close()) }
		if id == "" {
			// 新会话立即落盘模型记录，返回给客户端的 ID 之后才能 session/load。
			if err = ag.Store.Append(session.Entry{Type: "model_change", Provider: ag.Model.Provider, ModelID: ag.Model.ID}); err != nil {
				return nil, nil, errors.Join(err, closeSession())
			}
		}
		return ag, closeSession, nil
	}
}
