package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type Policy struct {
	Effect string `json:"effect"`
	Risk   string `json:"risk"`
}
type Permission struct {
	CallID    string
	Tool      string
	Policy    Policy
	Reason    string
	Arguments json.RawMessage
}
type Confirm func(context.Context, Permission) bool

func ValidMode(mode string) bool {
	return mode == "read-only" || mode == "workspace" || mode == "confirm" || mode == "trusted"
}

// 外部工具的提示元数据不是授权依据。未知工具一律按外部副作用处理。
func builtinPolicy(name string) Policy {
	switch name {
	case "read", "grep", "find", "ls":
		return Policy{"read_only", "low"}
	case "write", "edit":
		return Policy{"write_local", "low"}
	default:
		return Policy{"write_external", "high"}
	}
}

func resolvedPath(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, nil
	}
	if !os.IsNotExist(err) {
		return "", err
	}
	parent := filepath.Dir(path)
	if parent == path {
		return "", err
	}
	base, err := resolvedPath(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(base, filepath.Base(path)), nil
}

func (r *Registry) authorize(ctx context.Context, e entry, callID string, raw json.RawMessage) error {
	mode := r.Mode
	if mode == "" {
		mode = "workspace"
	}
	if !ValidMode(mode) {
		return fmt.Errorf("invalid permission mode %q", mode)
	}
	if mode == "trusted" {
		return nil
	}
	if mode == "read-only" && e.policy.Effect != "read_only" {
		return fmt.Errorf("permission denied: %s is unavailable in read-only mode", e.tool.Name)
	}
	reason := "tool can execute commands or affect external systems"
	if e.policy.Effect != "write_external" {
		var args struct{ Path string }
		if err := json.Unmarshal(raw, &args); err != nil {
			return err
		}
		root, err := resolvedPath(r.CWD)
		if err != nil {
			return err
		}
		path, err := resolvedPath(r.path(args.Path))
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			if mode != "confirm" || e.policy.Effect == "read_only" {
				return nil
			}
			reason = "tool writes to the workspace"
		} else {
			reason = "path is outside the working directory: " + path
		}
	}
	if mode != "read-only" && r.Confirm != nil && r.Confirm(ctx, Permission{CallID: callID, Tool: e.tool.Name, Policy: e.policy, Reason: reason, Arguments: raw}) {
		return ctx.Err()
	}
	return fmt.Errorf("permission denied for %s: %s; authorize interactively or explicitly use --permissions trusted", e.tool.Name, reason)
}
