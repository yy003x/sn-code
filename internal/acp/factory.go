package acp

import (
	"context"
	"errors"
	"fmt"

	"github.com/yy003x/sn-code/internal/agent"
	"github.com/yy003x/sn-code/internal/config"
	"github.com/yy003x/sn-code/internal/mcpclient"
	"github.com/yy003x/sn-code/internal/session"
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
		store := session.New(c.Dir, cwd, true)
		if id != "" {
			list, err := session.Scan(c.Dir, cwd)
			if err != nil {
				return nil, nil, err
			}
			path := ""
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
			store, err = session.Resume(path)
			if err != nil {
				return nil, nil, err
			}
		}
		selector := model
		if selector == "" {
			selector = store.Model()
		}
		selected, err := c.Select(selector)
		if err != nil {
			store.Close()
			return nil, nil, err
		}
		ag, err := agent.New(c, selected, store, false)
		if err != nil {
			store.Close()
			return nil, nil, err
		}
		manager, err := mcpclient.Connect(ctx, c, ag.Tools, false)
		if err != nil {
			store.Close()
			return nil, nil, err
		}
		if id == "" {
			err = store.Append(session.Entry{Type: "model_change", Provider: selected.Provider, ModelID: selected.ID})
		}
		closeSession := func() error { return errors.Join(manager.Close(), store.Close()) }
		if err != nil {
			closeSession()
			return nil, nil, err
		}
		return ag, closeSession, nil
	}
}
