package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"github.com/yy003x/sn-code/internal/ai"
	"github.com/yy003x/sn-code/internal/config"
)

const clientID = "app_EMoamEEZ73f0CkXaXp7hrann"
const issuer = "https://auth.openai.com"
const redirect = "http://localhost:1455/auth/callback"

type Credential struct {
	Type      string `json:"type"`
	Key       string `json:"key,omitempty"`
	Access    string `json:"access,omitempty"`
	Refresh   string `json:"refresh,omitempty"`
	Expires   int64  `json:"expires,omitempty"`
	AccountID string `json:"accountId,omitempty"`
}

type Store struct{ Dir string }

func (s Store) read() (map[string]Credential, error) {
	values := map[string]Credential{}
	err := config.ReadJSON(filepath.Join(s.Dir, "auth.json"), &values)
	return values, err
}

func (s Store) modify(ctx context.Context, f func(map[string]Credential) error) error {
	if err := os.MkdirAll(s.Dir, 0700); err != nil {
		return err
	}
	lock := flock.New(filepath.Join(s.Dir, "auth.json.lock"))
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ok, err := lock.TryLockContext(ctx, 50*time.Millisecond)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("auth store is locked")
	}
	defer lock.Unlock()
	values, err := s.read()
	if err != nil {
		return err
	}
	if err = f(values); err != nil {
		return err
	}
	return config.WriteJSON(filepath.Join(s.Dir, "auth.json"), values)
}

func (s Store) Set(ctx context.Context, provider string, credential Credential) error {
	return s.modify(ctx, func(v map[string]Credential) error {
		v[provider] = credential
		return nil
	})
}
func (s Store) Logout(ctx context.Context, provider string) error {
	return s.modify(ctx, func(v map[string]Credential) error {
		delete(v, provider)
		return nil
	})
}
func (s Store) Status() (map[string]string, error) {
	v, err := s.read()
	if err != nil {
		return nil, err
	}
	result := map[string]string{}
	for k, c := range v {
		status := c.Type
		if c.Type == "oauth" && c.Expires < time.Now().UnixMilli() {
			status += " (refresh needed)"
		}
		result[k] = status
	}
	return result, nil
}

func (s Store) Resolve(ctx context.Context, m ai.Model) (string, string, error) {
	return s.resolve(ctx, m, true)
}

// Check 只检查本地凭据和环境引用，不刷新 OAuth，也不发起网络请求。
func (s Store) Check(m ai.Model) error {
	_, _, err := s.resolve(context.Background(), m, false)
	return err
}

func (s Store) resolve(ctx context.Context, m ai.Model, refresh bool) (string, string, error) {
	values, err := s.read()
	if err != nil {
		return "", "", err
	}
	c, ok := values[m.Provider]
	if ok && c.Type == "oauth" {
		if m.Provider != "openai-codex" {
			return "", "", fmt.Errorf("OAuth for %s is not supported in this Go release", m.Provider)
		}
		if c.Expires <= time.Now().Add(time.Minute).UnixMilli() {
			if !refresh {
				return "", "", fmt.Errorf("OAuth refresh required for %s; doctor does not contact the provider", m.Provider)
			}
			err = s.modify(ctx, func(v map[string]Credential) error {
				c = v[m.Provider]
				if c.Expires > time.Now().Add(time.Minute).UnixMilli() {
					return nil
				}
				next, e := exchange(ctx, url.Values{"grant_type": {"refresh_token"}, "client_id": {clientID}, "refresh_token": {c.Refresh}})
				if e != nil {
					return e
				}
				c = next
				v[m.Provider] = c
				return nil
			})
			if err != nil {
				return "", "", err
			}
		}
		return c.Access, c.AccountID, nil
	}
	source := m.KeySource
	if ok && c.Type == "api_key" {
		source = c.Key
	}
	if source == "" {
		name := map[string]string{"openai": "OPENAI_API_KEY", "anthropic": "ANTHROPIC_API_KEY"}[m.Provider]
		if name != "" {
			source = os.Getenv(name)
		}
	}
	if v, ok := os.LookupEnv(source); ok && v != "" {
		source = v
	}
	key, err := config.ResolveValue(source)
	if err != nil {
		return "", "", err
	}
	if key == "" {
		if m.AuthHeader != nil && !*m.AuthHeader {
			return "", "", nil
		}
		return "", "", fmt.Errorf("No API key for %s. Set models.json apiKey or run sn-code auth login %s", m.Provider, m.Provider)
	}
	account := ""
	if m.API == "openai-codex-responses" {
		account, err = accountID(key)
		if err != nil {
			return "", "", err
		}
	}
	return key, account, nil
}

func accountID(token string) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", fmt.Errorf("Codex OAuth token has no account identity")
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", fmt.Errorf("invalid Codex token")
	}
	var claims map[string]json.RawMessage
	if json.Unmarshal(b, &claims) != nil {
		return "", fmt.Errorf("invalid Codex token claims")
	}
	var claim struct {
		AccountID string `json:"chatgpt_account_id"`
	}
	if json.Unmarshal(claims["https://api.openai.com/auth"], &claim) != nil || claim.AccountID == "" {
		return "", fmt.Errorf("Codex token is missing account identity")
	}
	return claim.AccountID, nil
}

func exchange(ctx context.Context, form url.Values) (Credential, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, issuer+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return Credential{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := (&http.Client{Timeout: 45 * time.Second}).Do(req)
	if err != nil {
		return Credential{}, fmt.Errorf("OAuth token request failed: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return Credential{}, fmt.Errorf("OAuth token request failed: HTTP %d; login again if refresh expired", res.StatusCode)
	}
	var t struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Expires int64  `json:"expires_in"`
	}
	if err = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&t); err != nil {
		return Credential{}, err
	}
	if t.Access == "" || t.Refresh == "" || t.Expires <= 0 {
		return Credential{}, fmt.Errorf("OAuth response missing token fields")
	}
	id, err := accountID(t.Access)
	if err != nil {
		return Credential{}, err
	}
	return Credential{Type: "oauth", Access: t.Access, Refresh: t.Refresh, Expires: time.Now().Add(time.Duration(t.Expires) * time.Second).UnixMilli(), AccountID: id}, nil
}

func (s Store) Login(ctx context.Context, method string, notify func(string)) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	var credential Credential
	var err error
	if method == "device" {
		credential, err = deviceLogin(ctx, notify)
	} else {
		credential, err = browserLogin(ctx, notify)
	}
	if err != nil {
		return err
	}
	return s.Set(ctx, "openai-codex", credential)
}

func browserLogin(ctx context.Context, notify func(string)) (Credential, error) {
	verifierBytes := make([]byte, 32)
	stateBytes := make([]byte, 24)
	if _, err := rand.Read(verifierBytes); err != nil {
		return Credential{}, err
	}
	if _, err := rand.Read(stateBytes); err != nil {
		return Credential{}, err
	}
	verifier := base64.RawURLEncoding.EncodeToString(verifierBytes)
	hash := sha256.Sum256([]byte(verifier))
	state := base64.RawURLEncoding.EncodeToString(stateBytes)
	listener, err := net.Listen("tcp", "127.0.0.1:1455")
	if err != nil {
		return Credential{}, fmt.Errorf("OAuth callback port 1455 unavailable; use sn-code auth login openai-codex --device: %w", err)
	}
	defer listener.Close()
	codes := make(chan string, 1)
	failures := make(chan error, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/auth/callback", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("state") != state {
			http.Error(w, "Invalid state", 400)
			return
		}
		if r.URL.Query().Get("error") != "" {
			select {
			case failures <- fmt.Errorf("OAuth authorization declined"):
			default:
			}
			http.Error(w, "Authorization declined", 400)
			return
		}
		code := r.URL.Query().Get("code")
		if code == "" {
			http.Error(w, "Missing code", 400)
			return
		}
		select {
		case codes <- code:
		default:
		}
		_, _ = io.WriteString(w, "sn-code authorization received. You can close this tab.")
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	defer server.Close()
	go func() {
		if e := server.Serve(listener); e != nil && e != http.ErrServerClosed {
			select {
			case failures <- e:
			default:
			}
		}
	}()
	values := url.Values{"client_id": {clientID}, "response_type": {"code"}, "redirect_uri": {redirect}, "scope": {"openid profile email offline_access"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(hash[:])}, "code_challenge_method": {"S256"}, "state": {state}, "id_token_add_organizations": {"true"}, "codex_cli_simplified_flow": {"true"}, "originator": {"sn-code"}}
	notify("Open this URL to sign in:\n" + issuer + "/oauth/authorize?" + values.Encode())
	select {
	case <-ctx.Done():
		return Credential{}, ctx.Err()
	case err := <-failures:
		return Credential{}, err
	case code := <-codes:
		return exchange(ctx, url.Values{"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {code}, "code_verifier": {verifier}, "redirect_uri": {redirect}})
	}
}

func deviceLogin(ctx context.Context, notify func(string)) (Credential, error) {
	post := func(path string, body any) (*http.Response, error) {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, "POST", issuer+path, bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		return (&http.Client{Timeout: 45 * time.Second}).Do(req)
	}
	res, err := post("/api/accounts/deviceauth/usercode", map[string]string{"client_id": clientID})
	if err != nil {
		return Credential{}, err
	}
	var device struct {
		ID       string          `json:"device_auth_id"`
		Code     string          `json:"user_code"`
		Interval json.RawMessage `json:"interval"`
	}
	if res.StatusCode != 200 {
		res.Body.Close()
		return Credential{}, fmt.Errorf("device login failed: HTTP %d", res.StatusCode)
	}
	err = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&device)
	res.Body.Close()
	if err != nil {
		return Credential{}, err
	}
	if device.ID == "" || device.Code == "" {
		return Credential{}, fmt.Errorf("invalid device login response")
	}
	seconds, err := strconv.ParseFloat(strings.Trim(string(device.Interval), "\""), 64)
	if err != nil || seconds < 1 {
		seconds = 5
	}
	notify("Open " + issuer + "/codex/device and enter code: " + device.Code)
	for {
		timer := time.NewTimer(time.Duration(seconds * float64(time.Second)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return Credential{}, ctx.Err()
		case <-timer.C:
		}
		res, err = post("/api/accounts/deviceauth/token", map[string]string{"device_auth_id": device.ID, "user_code": device.Code})
		if err != nil {
			return Credential{}, err
		}
		var data struct {
			Code     string          `json:"authorization_code"`
			Verifier string          `json:"code_verifier"`
			Error    json.RawMessage `json:"error"`
		}
		err = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&data)
		res.Body.Close()
		if res.StatusCode == 403 || res.StatusCode == 404 {
			continue
		}
		if err != nil {
			return Credential{}, err
		}
		if bytes.Contains(data.Error, []byte("slow_down")) {
			seconds += 5
			continue
		}
		if bytes.Contains(data.Error, []byte("authorization_pending")) {
			continue
		}
		if res.StatusCode != 200 || data.Code == "" || data.Verifier == "" {
			return Credential{}, fmt.Errorf("device authorization failed: HTTP %d", res.StatusCode)
		}
		return exchange(ctx, url.Values{"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {data.Code}, "code_verifier": {data.Verifier}, "redirect_uri": {issuer + "/deviceauth/callback"}})
	}
}
