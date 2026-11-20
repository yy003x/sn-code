package session

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"github.com/yy003x/sn-code/internal/ai"
)

type Header struct {
	Type          string `json:"type"`
	Version       int    `json:"version"`
	ID            string `json:"id"`
	Timestamp     string `json:"timestamp"`
	CWD           string `json:"cwd"`
	ParentSession string `json:"parentSession,omitempty"`
}
type Entry struct {
	Type             string      `json:"type"`
	ID               string      `json:"id"`
	ParentID         *string     `json:"parentId"`
	Timestamp        string      `json:"timestamp"`
	Message          *ai.Message `json:"message,omitempty"`
	Provider         string      `json:"provider,omitempty"`
	ModelID          string      `json:"modelId,omitempty"`
	Thinking         string      `json:"thinkingLevel,omitempty"`
	Summary          string      `json:"summary,omitempty"`
	FirstKeptEntryID string      `json:"firstKeptEntryId,omitempty"`
	TokensBefore     int         `json:"tokensBefore,omitempty"`
	Name             string      `json:"name,omitempty"`
}

type Store struct {
	Header  Header
	Path    string
	Entries []Entry
	Leaf    string
	lock    *flock.Flock
	file    *os.File
}

func ID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func New(dir, cwd string, persist bool) *Store {
	now := time.Now().UTC()
	s := &Store{Header: Header{Type: "session", Version: 3, ID: ID(), Timestamp: now.Format(time.RFC3339Nano), CWD: cwd}}
	if persist {
		hash := sha256.Sum256([]byte(cwd))
		s.Path = filepath.Join(dir, "sessions", hex.EncodeToString(hash[:8]), now.Format("2006-01-02T15-04-05.000Z")+"_"+s.Header.ID+".jsonl")
	}
	return s
}

func (s *Store) open() error {
	if s.Path == "" || s.file != nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0700); err != nil {
		return err
	}
	s.lock = flock.New(s.Path + ".lock")
	ok, err := s.lock.TryLock()
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("session is already open: %s", s.Path)
	}
	s.file, err = os.OpenFile(s.Path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		s.lock.Unlock()
		s.lock = nil
		return err
	}
	b, err := json.Marshal(s.Header)
	if err == nil {
		_, err = s.file.Write(append(b, '\n'))
	}
	if err == nil {
		err = s.file.Sync()
	}
	if err != nil {
		s.Close()
		return err
	}
	return nil
}

func (s *Store) Append(e Entry) error {
	if err := s.open(); err != nil {
		return err
	}
	e.ID = ID()
	e.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	if s.Leaf != "" {
		parent := s.Leaf
		e.ParentID = &parent
	}
	if s.file != nil {
		b, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if _, err = s.file.Write(append(b, '\n')); err != nil {
			return err
		}
		if err = s.file.Sync(); err != nil {
			return err
		}
	}
	s.Entries = append(s.Entries, e)
	s.Leaf = e.ID
	return nil
}

func (s *Store) AddMessage(m ai.Message) error { return s.Append(Entry{Type: "message", Message: &m}) }

func (s *Store) Close() error {
	var err error
	if s.file != nil {
		err = s.file.Close()
		s.file = nil
	}
	if s.lock != nil {
		if e := s.lock.Unlock(); err == nil {
			err = e
		}
		s.lock = nil
	}
	return err
}

func Resume(path string) (*Store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	lock := flock.New(abs + ".lock")
	ok, err := lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("session is already open: %s", path)
	}
	s, err := read(abs)
	if err != nil {
		lock.Unlock()
		return nil, err
	}
	f, err := os.OpenFile(abs, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		lock.Unlock()
		return nil, err
	}
	s.lock = lock
	s.file = f
	return s, nil
}

func read(path string) (*Store, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readFrom(f, path)
}

func readFrom(input io.Reader, path string) (*Store, error) {
	r := bufio.NewReader(input)
	s := &Store{Path: path}
	line := 0
	ids := map[string]bool{}
	var err error
	for {
		b, e := r.ReadBytes('\n')
		if e != nil && e != io.EOF {
			return nil, e
		}
		if len(b) == 0 && e == io.EOF {
			break
		}
		line++
		if b[len(b)-1] != '\n' {
			return nil, fmt.Errorf("session %s has an incomplete final record; preserve the file and repair before resuming", path)
		}
		if line == 1 {
			if err = json.Unmarshal(b, &s.Header); err != nil {
				return nil, err
			}
			if s.Header.Type != "session" || s.Header.Version != 3 || s.Header.ID == "" {
				return nil, fmt.Errorf("unsupported session header in %s", path)
			}
			continue
		}
		var entry Entry
		if err = json.Unmarshal(b, &entry); err != nil {
			return nil, fmt.Errorf("session line %d: %w", line, err)
		}
		if entry.ID == "" || ids[entry.ID] {
			return nil, fmt.Errorf("invalid or duplicate entry ID at line %d", line)
		}
		if entry.ParentID != nil && !ids[*entry.ParentID] {
			return nil, fmt.Errorf("missing parent at session line %d", line)
		}
		switch entry.Type {
		case "message":
			if entry.Message == nil {
				return nil, fmt.Errorf("missing message at line %d", line)
			}
			switch entry.Message.Role {
			case "user", "assistant", "toolResult":
			default:
				return nil, fmt.Errorf("unsupported message role %q", entry.Message.Role)
			}
		case "model_change":
			if entry.Provider == "" || entry.ModelID == "" {
				return nil, fmt.Errorf("model_change requires provider/modelId; legacy sn-code sessions are not Pi sessions")
			}
		case "thinking_level_change", "compaction", "session_info", "branch_summary", "label", "custom", "usage":
		default:
			return nil, fmt.Errorf("session entry %q requires a capability not yet ported to Go", entry.Type)
		}
		ids[entry.ID] = true
		s.Entries = append(s.Entries, entry)
		s.Leaf = entry.ID
	}
	if line == 0 {
		return nil, fmt.Errorf("empty session file")
	}
	return s, nil
}

func (s *Store) Chain() []Entry {
	byID := map[string]Entry{}
	for _, e := range s.Entries {
		byID[e.ID] = e
	}
	var chain []Entry
	for id := s.Leaf; id != ""; {
		e, ok := byID[id]
		if !ok {
			break
		}
		chain = append(chain, e)
		if e.ParentID == nil {
			break
		}
		id = *e.ParentID
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain
}

func (s *Store) Messages() []ai.Message {
	chain := s.Chain()
	start := 0
	var result []ai.Message
	for i := len(chain) - 1; i >= 0; i-- {
		e := chain[i]
		if e.Type == "compaction" {
			result = append(result, ai.Text("user", "The conversation before this point was summarized:\n\n"+e.Summary))
			start = i + 1
			if e.FirstKeptEntryID != "" {
				for j := 0; j < i; j++ {
					if chain[j].ID == e.FirstKeptEntryID {
						start = j
						break
					}
				}
			}
			break
		}
	}
	for _, e := range chain[start:] {
		if e.Type == "message" && e.Message != nil {
			result = append(result, *e.Message)
		} else if e.Type == "branch_summary" {
			result = append(result, ai.Text("user", "Previous branch summary:\n"+e.Summary))
		}
	}
	return result
}

func (s *Store) Model() string {
	chain := s.Chain()
	for i := len(chain) - 1; i >= 0; i-- {
		if chain[i].Type == "model_change" {
			return chain[i].Provider + "/" + chain[i].ModelID
		}
	}
	return ""
}
func (s *Store) Name() string {
	for i := len(s.Entries) - 1; i >= 0; i-- {
		if s.Entries[i].Type == "session_info" {
			return s.Entries[i].Name
		}
	}
	return ""
}

func (s *Store) Branch(id string) error {
	for _, e := range s.Entries {
		if e.ID == id {
			if e.Type == "message" && e.Message != nil && (e.Message.Role == "toolResult" || len(e.Message.Calls()) > 0) {
				return fmt.Errorf("branch at a user message or completed assistant answer")
			}
			s.Leaf = id
			return s.Append(Entry{Type: "session_info", Name: s.Name()})
		}
	}
	return fmt.Errorf("unknown entry %q", id)
}

type Info struct {
	ID, Path, CWD, Name, Preview string
	Updated                      time.Time
}

type Issue struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}
type Listing struct {
	Sessions []Info  `json:"sessions"`
	Issues   []Issue `json:"issues"`
}

func List(dir, cwd string) ([]Info, error) {
	result, err := Scan(dir, cwd)
	if err != nil {
		return result.Sessions, err
	}
	if len(result.Issues) != 0 {
		return result.Sessions, fmt.Errorf("%d damaged sessions; run sn-code sessions for details", len(result.Issues))
	}
	return result.Sessions, nil
}

// SameDirectory 允许编辑器与终端使用同一目录的不同符号链接路径。
func SameDirectory(left, right string) bool {
	if left == right {
		return true
	}
	a, err := os.Stat(left)
	if err != nil {
		return false
	}
	b, err := os.Stat(right)
	return err == nil && os.SameFile(a, b)
}

func Scan(dir, cwd string) (Listing, error) {
	result := Listing{Sessions: []Info{}, Issues: []Issue{}}
	err := filepath.WalkDir(filepath.Join(dir, "sessions"), func(path string, e os.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if e.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		s, err := read(path)
		if err != nil {
			result.Issues = append(result.Issues, Issue{path, err.Error()})
			return nil
		}
		if cwd != "" && !SameDirectory(s.Header.CWD, cwd) {
			return nil
		}
		stat, err := e.Info()
		if err != nil {
			return err
		}
		info := Info{ID: s.Header.ID, Path: path, CWD: s.Header.CWD, Name: s.Name(), Updated: stat.ModTime()}
		for _, entry := range s.Entries {
			if entry.Message != nil && entry.Message.Role == "user" {
				info.Preview = entry.Message.Text()
				if len(info.Preview) > 160 {
					info.Preview = strings.ToValidUTF8(info.Preview[:160], "")
				}
				break
			}
		}
		result.Sessions = append(result.Sessions, info)
		return nil
	})
	sort.Slice(result.Sessions, func(i, j int) bool { return result.Sessions[i].Updated.After(result.Sessions[j].Updated) })
	return result, err
}
