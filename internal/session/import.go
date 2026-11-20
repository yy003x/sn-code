package session

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yy003x/sn-code/internal/ai"
)

// ImportRuntime 只读旧文件，在新目录验证完整副本后一次发布。重复导入同一 ID 不覆盖现有会话。
func ImportRuntime(dir, path string, selectModel func(string) (ai.Model, error)) (string, error) {
	source, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer source.Close()
	before, err := source.Stat()
	if err != nil {
		return "", err
	}
	if !before.Mode().IsRegular() {
		return "", fmt.Errorf("session import requires a regular file")
	}
	reader := bufio.NewReader(source)
	line, err := reader.ReadBytes('\n')
	if err != nil {
		return "", fmt.Errorf("incomplete session header: %w", err)
	}
	var header Header
	if err = json.Unmarshal(line, &header); err != nil {
		return "", err
	}
	if header.Type != "session" || header.Version != 3 || !filepath.IsAbs(header.CWD) || header.ID == "" || header.ID == "." || header.ID == ".." || filepath.Base(header.ID) != header.ID {
		return "", fmt.Errorf("invalid runtime session header")
	}
	folder := filepath.Dir(New(dir, header.CWD, true).Path)
	if err = os.MkdirAll(folder, 0700); err != nil {
		return "", err
	}
	out, err := os.CreateTemp(folder, ".import-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(out.Name())
	defer out.Close()
	if _, err = out.Write(line); err != nil {
		return "", err
	}
	names := map[string]string{}
	for n := 2; ; n++ {
		line, err = reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) && len(line) == 0 {
			break
		}
		if err != nil {
			return "", fmt.Errorf("incomplete session at line %d: %w", n, err)
		}
		record, err := convertRuntimeEntry(line, names, selectModel)
		if err != nil {
			return "", fmt.Errorf("session line %d: %w", n, err)
		}
		if err = json.NewEncoder(out).Encode(record); err != nil {
			return "", err
		}
	}
	if err = out.Sync(); err != nil {
		return "", err
	}
	if err = out.Close(); err != nil {
		return "", err
	}
	if _, err = read(out.Name()); err != nil {
		return "", err
	}
	after, err := source.Stat()
	if err != nil {
		return "", err
	}
	if before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return "", fmt.Errorf("source session changed during import")
	}
	target := filepath.Join(folder, "import-"+header.ID+".jsonl")
	if err = os.Link(out.Name(), target); err != nil {
		return "", err
	}
	return target, nil
}

type runtimeRecord struct {
	Type        string
	ID          string
	ParentID    string
	Timestamp   string
	ModelChange *struct{ Profile string }
	SessionInfo *struct{ Name string }
	Compaction  *struct {
		Summary, FirstKeptEntryID string
		TokensBefore              int
	}
	Custom  json.RawMessage
	Message *struct {
		Role, Content string
		Parts         []struct {
			Type, Text string
			Image      *struct{ URL string } `json:"image_url"`
		} `json:"content_parts"`
		Calls   []ai.Block `json:"tool_calls"`
		CallID  string     `json:"tool_call_id"`
		IsError bool       `json:"is_error"`
	}
}

func convertRuntimeEntry(line []byte, names map[string]string, selectModel func(string) (ai.Model, error)) (any, error) {
	var old runtimeRecord
	if err := json.Unmarshal(line, &old); err != nil {
		return nil, err
	}
	e := Entry{Type: old.Type, ID: old.ID, Timestamp: old.Timestamp}
	if old.ParentID != "" {
		e.ParentID = &old.ParentID
	}
	switch old.Type {
	case "model_change":
		if old.ModelChange == nil || old.ModelChange.Profile == "" {
			return nil, fmt.Errorf("missing legacy modelChange.profile")
		}
		m, err := selectModel(old.ModelChange.Profile)
		if err != nil {
			return nil, fmt.Errorf("map profile %q under settings.json profiles: %w", old.ModelChange.Profile, err)
		}
		e.Provider, e.ModelID = m.Provider, m.ID
	case "message":
		m := old.Message
		if m == nil {
			return nil, fmt.Errorf("missing message")
		}
		msg := ai.Message{Role: m.Role, ToolCallID: m.CallID, IsError: m.IsError}
		if old.Timestamp != "" {
			t, err := time.Parse(time.RFC3339Nano, old.Timestamp)
			if err != nil {
				return nil, err
			}
			msg.Timestamp = t.UnixMilli()
		}
		if m.Content != "" {
			msg.Content = append(msg.Content, ai.Block{Type: "text", Text: m.Content})
		}
		for _, p := range m.Parts {
			switch p.Type {
			case "text":
				msg.Content = append(msg.Content, ai.Block{Type: "text", Text: p.Text})
			case "image_url":
				if p.Image == nil {
					return nil, fmt.Errorf("missing image_url")
				}
				header, data, ok := strings.Cut(p.Image.URL, ",")
				if !ok || !strings.HasPrefix(header, "data:image/") || !strings.HasSuffix(header, ";base64") {
					return nil, fmt.Errorf("external image URLs cannot be imported as inline images")
				}
				msg.Content = append(msg.Content, ai.Block{Type: "image", MimeType: strings.TrimSuffix(strings.TrimPrefix(header, "data:"), ";base64"), Data: data})
			default:
				return nil, fmt.Errorf("unknown content part %q", p.Type)
			}
		}
		for _, call := range m.Calls {
			call.Type = "toolCall"
			names[call.ID] = call.Name
			msg.Content = append(msg.Content, call)
		}
		if m.Role == "tool" {
			msg.Role = "toolResult"
			msg.ToolName = names[m.CallID]
		}
		e.Message = &msg
	case "session_info":
		if old.SessionInfo == nil {
			return nil, fmt.Errorf("missing sessionInfo")
		}
		e.Name = old.SessionInfo.Name
	case "compaction":
		if old.Compaction == nil {
			return nil, fmt.Errorf("missing compaction")
		}
		e.Summary, e.FirstKeptEntryID, e.TokensBefore = old.Compaction.Summary, old.Compaction.FirstKeptEntryID, old.Compaction.TokensBefore
	case "custom", "branch_summary":
		if len(old.Custom) == 0 {
			return nil, fmt.Errorf("missing custom record")
		}
		return struct {
			Entry
			Data json.RawMessage `json:"data"`
		}{Entry: Entry{Type: "custom", ID: e.ID, ParentID: e.ParentID, Timestamp: e.Timestamp}, Data: old.Custom}, nil
	default:
		return nil, fmt.Errorf("unsupported legacy entry %q", old.Type)
	}
	return e, nil
}
