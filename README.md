# Hycode

独立的 Go 编程 AI 工具，拥有 TUI、AgentSession、上下文、文件与命令工具、Provider、Skills 和 MCP。行为以固定 Pi 源码基线为参考，见 [UPSTREAM.md](UPSTREAM.md)。

与 hycli 无源码依赖：hycli 只负责配置和启动进程，hycode 自己处理模型与任务。不读取 sn-runtime、`~/.sn` 或 `~/.pi/agent`，不提供 HTTP server。

## 构建与安装

需要 Go 1.26+，支持 macOS/Linux。核心运行不需要 Node、npm、Pi 或源码 checkout。

```sh
make build
./build/hycode --help
make install
hycode
```

默认安装独立二进制到 `~/.local/bin/hycode`，可用 `PREFIX=/some/prefix make install` 改变位置。安装器支持首次安装和更新本产品的 Go 二进制；拒绝覆盖其他命令或软链接，不改动配置和凭据。

升级时更新本仓源码并再次执行 `make install`。`hycode update` 提供操作提示，不调用 Pi 升级器。

## 使用

```sh
hycode                              # TUI
hycode --list-models                 # 本地目录，不发起模型请求
hycode --model openai/gpt-4.1
hycode --print "解释当前目录的项目结构"
hycode --mode json "检查当前代码"     # JSONL 事件流
hycode --continue                    # 恢复当前目录最近会话
hycode --resume <session-id-or-path>
hycode sessions
```

TUI 支持 `/model` 搜索并选择模型、`/new`、`/resume`、`/compact`、`/thinking`、`/skills`、`/mcp`、`/login`、`/logout`、`/name`、`/tree`、`/branch`、`/reload`、`/settings`、`/help`。Enter 发送，Alt+Enter 或 Ctrl+J 换行，PgUp/PgDn 滚动，Esc/Ctrl+C 中断任务，Ctrl+D 退出。

`--print` 的 stdout 只输出最终回答，工具进度和错误写入 stderr。`--mode json` 输出本产品事件，包括 `agent_start`、`message_start`、`text_delta`、`message_end`、`tool_execution_start/end`、`compaction_start/end`、`agent_end`、`error`。事件流不是完整 Pi RPC 协议；所有入口复用同一 AgentSession。

## 模型与认证

用户目录默认 `~/.hycode/agent`，可由 `HYCODE_CODING_AGENT_DIR` 覆盖。配置保留 Pi 的 `models.json`、`settings.json` 与 `auth.json` 核心字段。

```json
{
  "providers": {
    "my-api": {
      "api": "openai-completions",
      "baseUrl": "https://your-gateway.example/v1",
      "apiKey": "${MY_API_KEY}",
      "models": [{
        "id": "your-model",
        "name": "My model",
        "contextWindow": 128000,
        "maxTokens": 8192
      }]
    }
  }
}
```

保存为用户目录的 `models.json`，设置 `MY_API_KEY` 后运行 `hycode --model my-api/your-model`。支持 `anthropic-messages`、`openai-completions`、`openai-responses`、`openai-codex-responses`。Anthropic 的 baseUrl 可包含 `/v1`，不会重复追加。

内置 Anthropic/OpenAI/Codex 模型来自随仓静态目录。支持 provider 的 `baseUrl`、`headers`、`authHeader`、`modelOverrides`，以及模型的 `api`、`reasoning`、`input`、`contextWindow`、`maxTokens`。Shell 配置求值（`!command`）暂不支持，使用环境变量引用。

```sh
hycode auth login openai-codex           # 浏览器登录，本机 1455 回调
hycode auth login openai-codex --device  # 设备码登录
hycode auth login my-api --env MY_API_KEY
hycode auth status                       # 只读，不刷新 token
hycode auth logout openai-codex
```

OAuth 只使用 hycode 自己的 `auth.json`，不导入其他工具的凭据。刷新带独占锁，文件权限 0600。普通 API 也可直接使用 `OPENAI_API_KEY` / `ANTHROPIC_API_KEY`。

`settings.json` 示例：

```json
{
  "defaultProvider": "my-api",
  "defaultModel": "your-model",
  "defaultThinkingLevel": "off",
  "compaction": { "enabled": true, "reserveTokens": 16384, "keepRecentTokens": 20000 }
}
```

## 工具、Skills 与 MCP

内置 `read/write/edit/bash/grep/find/ls`，工具按当前进程的操作系统权限执行。`edit` 要求唯一精确匹配；bash 超时或取消会终止子进程组。大输出保存到用户目录 `tool-output/`，可手动清理。`--tools read,grep,find,ls` 限制可用工具，`--no-tools` 全部禁用。

Skills 从用户 `skills/`、`~/.agents/skills`、项目及祖先的 `.hycode/skills` / `.agents/skills` 发现，也可由 settings 的 `skills` 配置路径。元数据进入上下文，正文按需通过 read 加载；`/skill:name 任务` 显式调用，`disable-model-invocation` 只允许手动调用。用户目录和项目祖先的 `AGENTS.md` 按从上到下的顺序载入。

MCP 使用用户目录的 `mcp.json`：

```json
{
  "mcpServers": {
    "local": { "command": "/path/to/server", "args": [] },
    "remote": {
      "url": "https://your-server.example/mcp",
      "headers": { "Authorization": "Bearer ${MCP_TOKEN}" }
    }
  }
}
```

支持 stdio 和 Streamable HTTP、环境变量引用、工具发现与调用、超时和取消。工具名为 `mcp__server__tool`。项目 `.hycode/mcp.json` 需要启动时显式传 `--trust-project`；`--no-mcp` 禁用连接。用户指定的 MCP 服务或 Skill 脚本可以有自己的外部运行依赖。

## 会话与边界

会话保存为用户目录 `sessions/` 下的 JSONL，沿用 Pi v3 的核心消息、模型切换、压缩和分支字段。会话由单进程独占，追加后同步落盘；原始条目不会被压缩删除。恢复时不会自动重放缺少结果的工具调用。旧 sn-code 的 version 3 私有格式不属于兼容格式。

首版以当前日常使用为范围；明确暂缓项见 [功能对照](docs/compatibility.md)。已配置但不支持的执行能力会明确报错，不会伪装成执行成功。

与 hycli 配合只需 `{"command":"hycode","execArgs":["--print"]}`。两仓没有源码、配置或持久化依赖，后续 harness 集成另行设计。

## 开发验证

```sh
make test
make check             # 格式、vet、race
make build
sh scripts/check-install.sh
```

默认测试使用临时目录，不调用真实模型。MCP 集成测试使用真实 SDK 服务端和临时文件系统。真实模型验收须显式运行 `scripts/smoke-live.py`，参见脚本 `--help`；不会自动加入测试或 CI。
