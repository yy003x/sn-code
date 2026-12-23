# sn-code

独立的 Go 编程 AI 工具，拥有 TUI、AgentSession、上下文、文件与命令工具、Provider、Skills 和 MCP。行为以固定 Pi 源码基线为参考，见 [UPSTREAM.md](UPSTREAM.md)。

本仓构建两个命令：`sn-code` 提供 TUI 和基于 Pi 改造的编程 Agent（print、JSON 事件流、ACP 都是 Agent 入口）；`sn-llm` 直接调用模型 API，见 [sn-llm 使用说明](docs/llm.md)。两者共用同一套 Provider 协议适配、模型配置与凭据，一起安装。外部 CLI 工具的启动和会话控制由 `sn-cli` 维护，与本仓独立构建，各自管理配置与凭据。

## 构建与安装

需要 Go 1.26+，支持 macOS/Linux。核心运行不需要 Node、npm、Pi 或源码 checkout。

```sh
make build
./build/sn-code --help
make install
sn-code
```

默认安装独立二进制到 `~/.local/bin/sn-code` 与 `~/.local/bin/sn-llm`，可用 `PREFIX=/some/prefix make install` 改变位置。安装器支持首次安装和更新本产品的 Go 二进制；任一目标是其他命令或软链接时两个都不安装，不改动配置和凭据。

升级时更新本仓源码并再次执行 `make install`。`sn-code update` 提供操作提示，不调用 Pi 升级器。

`make release VERSION=0.2.0` 生成 macOS/Linux × arm64/amd64 的独立归档（每个归档含 sn-code 与 sn-llm）及 SHA-256 `checksums.txt`，输出到 `release/0.2.0/`；`VERSION=0.2.0 sh scripts/check-release.sh` 校验全部归档并运行本机目标。下载后先核对校验和，再解压安装其中的二进制。推送 `v*` 版本标签的工作流构建并创建 GitHub draft release；本地构建不会提交、推送或发布。各平台归档可以跨平台构建，执行验证只覆盖当前主机目标。

## 使用

```sh
sn-code                              # TUI
sn-code --list-models                 # 本地目录，不发起模型请求
sn-code --model openai/gpt-4.1
sn-code --print "解释当前目录的项目结构"
sn-code --mode json "检查当前代码"     # JSONL 事件流
sn-code acp                           # 编辑器 ACP v1，经标准输入输出通信
sn-llm --model openai/gpt-4.1 "问题"   # 单次模型 API 调用，不执行工具，见 docs/llm.md
sn-code --resume list                 # 打开交互会话选择器
sn-code --continue                    # 恢复当前目录最近会话
sn-code --resume <session-id-or-path>
sn-code sessions
sn-code doctor --json                  # 离线检查，不调用模型或连接 MCP
sn-code --permissions read-only --no-mcp --print "分析当前项目"
sn-code --permissions trusted --print "执行已授权的完整任务"
```

TUI 中输入 `!命令` 可直接执行 shell，结果写入当前会话；运行时追加的文本在模型轮次边界送入。工具授权可按 y 允许一次、a 允许本会话使用该工具、n 拒绝。TUI 支持 `/model` 搜索并选择模型、`/new`、`/resume`、`/compact`、`/thinking`、`/skills`、`/mcp`、`/login`、`/logout`、`/name`、`/tree`、`/branch`、`/reload`、`/settings`、`/help`。Enter 发送，Alt+Enter 或 Ctrl+J 换行，PgUp/PgDn 滚动，Esc/Ctrl+C 中断任务，Ctrl+D 退出。

`--print` 的 stdout 只输出最终回答，工具进度和错误写入 stderr。`--mode json` 输出本产品事件，包括 `agent_start`、`message_start`、`text_delta`、`message_end`、`tool_execution_start/end`、`compaction_start/end`、`agent_end`。任务以唯一的 `type=result, schemaVersion=1` 事件结束，内含 `status=success|failed|cancelled`、`sessionId`、`stopReason`、累计 `usage` 和结构化 `error`（code/phase/retryable/httpStatus）；启动失败也输出失败结果。输出流断开时无法保证终态送达。`message_end` 是生成完成通知，消费者应以最终 result 判断任务结果。事件流不是完整 Pi RPC 协议；所有入口复用同一 AgentSession。

任务默认限时 30m、64 次模型轮次和 100 次工具调用，可用 `--timeout`、`--max-turns`、`--max-tool-calls` 调整。单次模型调用（含重试）默认 10m，SSE 无数据上限 90s，可用 `--model-timeout` / `--idle-timeout` 调整。网络/部分暂时性 HTTP 错误仅在尚未产生响应事件时重试，默认至多 3 次，`--attempts 1` 禁用重试；已输出的响应和工具副作用不自动重放。Retry-After 超过 5 秒时直接返回带等待信息的错误。

`--diagnostics` 可选记录用户目录 `logs/YYYYMMDD/attempts-*.jsonl`，仅包含请求/会话 ID、模型、次数、耗时、usage 和错误分类，不保存提示词、工具参数、HTTP 头、URL 或错误正文。日志失败提示到 stderr，不改变任务结果。Provider 错误展示移除 URL 查询值和已解析认证值。

## 模型与认证

用户目录默认 `~/.sn/agents`，可由 `SN_CODE_AGENT_DIR` 覆盖。配置保留 Pi 的 `models.json`、`settings.json` 与 `auth.json` 核心字段。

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

保存为用户目录的 `models.json`，设置 `MY_API_KEY` 后运行 `sn-code --model my-api/your-model`。支持 `anthropic-messages`、`openai-completions`、`openai-responses`、`openai-codex-responses`。Anthropic 的 baseUrl 可包含 `/v1`，不会重复追加。

内置 Anthropic/OpenAI/Codex 模型来自随仓静态目录。支持 provider 的 `baseUrl`、`headers`、`authHeader`、`modelOverrides`，以及模型的 `api`、`reasoning`、`input`、`contextWindow`、`maxTokens`。只支持整包响应的网关可在 provider 或模型上设置 `"compat": {"supportsStreaming": false}`（Codex Responses 除外）。Shell 配置求值（`!command`）暂不支持，使用环境变量引用。

```sh
sn-code auth login openai-codex           # 浏览器登录，本机 1455 回调
sn-code auth login openai-codex --device  # 设备码登录
sn-code auth login my-api --env MY_API_KEY
sn-code auth status                       # 只读，不刷新 token
sn-code auth logout openai-codex
```

OAuth 只使用 sn-code 自己的 `auth.json`，不导入其他工具的凭据。刷新带独占锁，文件权限 0600。普通 API 也可直接使用 `OPENAI_API_KEY` / `ANTHROPIC_API_KEY`。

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

内置 `read/write/edit/bash/grep/find/ls`。`write/edit` 使用同目录临时文件同步后原子替换，保留文件权限；拒绝直接替换符号链接和特殊文件。`edit` 支持唯一精确匹配或 `edits: [{oldText,newText}, ...]`，所有替换针对同一原始版本，拒绝重叠和已观察到的并发修改，保留 BOM/CRLF 并返回改动预览。该检查不等于跨进程文件事务。bash 超时或取消会终止子进程组。大输出保存到用户目录 `tool-output/`，可手动清理。

权限由 `--permissions` 指定：默认 `workspace` 允许工作目录内的文件读写，工作区外路径、shell 和 MCP 工具需在 TUI 中授权；n 拒绝，Esc 中断。非交互模式遇到需要确认的调用直接拒绝，不等待输入。`confirm` 对工作区内的写操作也要求授权，ACP 使用这一模式。`read-only` 仅允许工作区内只读文件工具；`trusted` 显式预授权全部已启用工具。`--tools read,grep,find,ls` 进一步限制工具集合，`--no-tools` 全部禁用。这是应用层调用授权，不是 OS 沙箱；已授权的 shell/MCP 仍按当前用户权限执行。MCP 启动和握手独立于工具权限，需要完全禁止连接时使用 `--no-mcp`。

grep/find 在 Git 仓库中通过系统 `git check-ignore` 处理嵌套 `.gitignore`、取反和全局 excludes，Git 缺失或检查失败会明确报错；非 Git 目录不需要 Git。显式指定单个文件仍可读取；`.git`、`node_modules` 默认跳过。非 Git 的 `.ignore` 规则暂不支持。

Skills 从用户 `skills/`、`~/.agents/skills`、项目及祖先的 `.sn/agents/skills` / `.agents/skills` 发现，也可由 settings 的 `skills` 配置路径。元数据进入上下文，正文按需通过 read 加载；`/skill:name 任务` 显式调用，`disable-model-invocation` 只允许手动调用。用户目录和项目祖先的 `AGENTS.md` 按从上到下的顺序载入。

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

支持 stdio 和 Streamable HTTP、环境变量引用、工具发现与调用、超时和取消。工具名为 `mcp__server__tool`。项目 `.sn/agents/mcp.json` 需要启动时显式传 `--trust-project`；`--no-mcp` 禁用连接。用户指定的 MCP 服务或 Skill 脚本可以有自己的外部运行依赖。

## 会话与边界

会话保存为用户目录 `sessions/` 下的 JSONL，沿用 Pi v3 的核心消息、模型切换、压缩和分支字段。会话由单进程独占，追加后同步落盘；原始条目不会被压缩删除。恢复时不会自动重放缺少结果的工具调用。模型别名可在 `~/.sn/agents/settings.json` 的 `"profiles": {"api-cc":"anthropic/模型ID"}` 中映射到已配置模型，`--model` 和 `--profile` 都接受别名。

上下文估算包含系统提示和工具 schema，仍是近似 token 估算。压缩用有界分块滚动摘要，省略图片二进制和思考签名、限制工具输出，全部摘要成功后才写入压缩条目。

`sn-code sessions` 输出 `{sessions, issues}`，损坏文件不会阻断其他会话列出和恢复；TUI 和 continue 会显示损坏警告。`sn-code sessions repair <path>` 只预览修复；显式加 `--apply` 后先保存 0600 原始备份，再补末尾换行或删除未完成尾记录。有效但不支持的记录、中间损坏和正在使用的会话拒绝修复。

`sn-code doctor [--json] [--model provider/id] [--cwd dir]` 检查本地模型配置、凭据/环境引用、目录写权限、bash/git、会话和 MCP 清单；不创建目录、不刷新 OAuth、不调用模型或启动 MCP。它不能证明远端服务和真实模型可用。

首版以当前日常使用为范围；明确暂缓项见 [功能对照](docs/compatibility.md)。已配置但不支持的执行能力会明确报错，不会伪装成执行成功。

sn-cli 以普通 CLI Profile 启动本仓命令，例如 Agent 任务 `{"command":"sn-code","execArgs":["--print"]}`、单次 API 调用 `{"command":"sn-llm","execArgs":[]}`。两仓没有源码、配置或持久化依赖；原 sn-cli API Profile 的迁移见 [sn-llm 使用说明](docs/llm.md#从-sn-cli-api-profile-迁移)。

## 开发验证

```sh
make test
make check             # 格式、vet、race
make build
sh scripts/check-install.sh
```

默认测试使用临时目录，不调用真实模型。MCP 集成测试使用真实 SDK 服务端和临时文件系统。真实模型验收须显式运行 `scripts/smoke-live.py`，参见脚本 `--help`；不会自动加入测试或 CI。
