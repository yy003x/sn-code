// Package login 编排账号登录：选择授权方式、限定等待时间，并把凭据写入本产品的凭据库。
package login

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/yy003x/sn-code/internal/infrastructure/auth"
	"github.com/yy003x/sn-code/internal/infrastructure/config"
)

// Codex 让用户通过浏览器回调或设备码完成 openai-codex 授权并保存凭据，整个等待最多 15 分钟。
func Codex(ctx context.Context, store auth.Store, device bool, notify func(string)) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	authorize := auth.BrowserLogin
	if device {
		authorize = auth.DeviceLogin
	}
	credential, err := authorize(ctx, notify)
	if err != nil {
		return err
	}
	return store.Set(ctx, "openai-codex", credential)
}

// EnvKey 让 provider 通过环境变量取得 API key；凭据库只记录变量名，不保存密钥本身。
func EnvKey(ctx context.Context, store auth.Store, provider, name string) error {
	if !config.ValidEnvName(name) {
		// 不回显输入：用户可能把密钥误当作变量名粘贴进来。
		return errors.New("an environment variable name is required; do not paste API keys")
	}
	if os.Getenv(name) == "" {
		return fmt.Errorf("environment variable %s is not set", name)
	}
	return store.Set(ctx, provider, auth.Credential{Type: "api_key", Key: "${" + name + "}"})
}
