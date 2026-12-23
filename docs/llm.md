# sn-llm：直接模型调用

`sn-llm` 向模型 API 发出一次请求并输出结果，供脚本和其他工具以命令方式使用 LLM API。它与 `sn-code` 在同一仓库构建、一起安装，共用 Provider 层（`internal/infrastructure/ai`）、模型目录、`models.json`、`settings.json` 别名和 `auth.json` 凭据；不加载 Skills、MCP 或工具，不写会话。模型请求的工具调用原样返回，由调用方决定是否执行以及如何进入下一轮。登录使用 `sn-code auth login <provider>` 或 TUI 的 `/login`，模型列表用 `sn-code --list-models`。

```sh
sn-llm --model openai/gpt-4.1 "用一句话解释 SSE"
echo "总结以下内容……" | sn-llm --model my-api/your-model --mode json
sn-llm --model anthropic/claude-sonnet-4-5 --image ./shot.png "图里有什么"
sn-llm --model my-api/your-model --request-file request.json --mode json
```

## 与 sn-code 的分工

```mermaid
flowchart TD
  A[sn-code：TUI · print · JSON · ACP] --> B[application/agent<br/>多轮循环 · 工具 · 会话 · 压缩]
  C[sn-llm] --> D[application/call<br/>单次请求 · 输入校验 · requires_action]
  B --> E[infrastructure/ai：Client.Complete<br/>协议适配 · 流式/整包 · 重试 · 超时 · 错误脱敏]
  D --> E
  B --> F[config · auth：models.json · settings.json · auth.json]
  D --> F
```

两个入口只经 `ai.Client.Complete` 发请求，客户端统一由 `auth.Store.Client()` 装配，因此同一模型在两边的凭据、请求头、别名、重试和错误分类一致。sn-llm 的二进制不链接 TUI、MCP、工具与 Agent。

## 输入

- 位置参数是提示词，多个参数以空格连接；`@path` 读取文本文件。stdin 不是终端时追加到提示词之后，上限 4 MiB。
- `--system <text|@file>` 设置系统提示。
- `--image <path>` 附加图片，可重复；按文件内容识别 PNG、JPEG、GIF、WebP，单张上限 20 MiB。模型的 `input` 未包含 `image` 时拒绝。
- `--request-file <path|->` 读取完整请求，`-` 表示 stdin，上限 64 MiB。它与提示词、`--system`、`--image` 和生成参数互斥。请求、消息和内容块中的未知字段以及顶层 JSON 后的非空白内容都视为错误。

请求文件的消息沿用会话的 Pi 消息格式：

```json
{
  "system": "你是代码审查助手",
  "messages": [
    {"role": "user", "content": "检查这个函数"},
    {"role": "assistant", "content": [
      {"type": "toolCall", "id": "call_1", "name": "read_file", "arguments": {"path": "a.go"}}
    ]},
    {"role": "toolResult", "toolCallId": "call_1", "content": "package main ..."}
  ],
  "tools": [
    {"name": "read_file", "description": "读取文件", "parameters": {"type": "object", "properties": {"path": {"type": "string"}}}}
  ],
  "options": {"maxTokens": 2048, "temperature": 0.2, "thinking": "low", "extraBody": {"seed": 7}}
}
```

`content` 可以是字符串，也可以是 `text`、`image`（`data` 为 base64，带 `mimeType`）、`toolCall`、`thinking` 块数组。最后一条必须是 `user` 或 `toolResult`；`toolResult` 必须对应前面助手消息中的 `toolCall` id。

## 生成参数

| 参数 | 请求文件字段 | 说明 |
| --- | --- | --- |
| `--thinking <level>` | `thinking` | off/minimal/low/medium/high/xhigh/max；缺省取 settings 的 `defaultThinkingLevel` |
| `--max-tokens <n>` | `maxTokens` | 正整数，不得超过模型上限。缺省取模型 `maxTokens` 与 8192 的较小值。Codex Responses 由服务端决定上限，显式设置会报错 |
| `--temperature <0-2>` | `temperature` | |
| `--top-p <0-1>` | `topP` | |
| `--stop <text>` | `stop` | 可重复，最多 4 个；Responses 与 Codex Responses 不支持 |
| `--param <key=JSON>` | `extraBody` | 厂商特有字段，合入请求体顶层，可重复 |

`--param` 的值必须是单个 JSON 值，例如 `--param seed=7`、`--param 'metadata={"run":"a"}'`、`--param 'user="u1"'`。extra body 只能新增字段：`model`、`messages`、`input`、`system`、`instructions`、`tools`、`stream`、各类 token 上限、`temperature`、`top_p`、`stop`、`stop_sequences` 必须用对应参数；`background`、`conversation`、`previous_response_id`、`context_management`、`container`、`mcp_servers`、`modalities`、`audio`、`n`、`functions`、`function_call` 会引入服务端会话、后台任务或多候选结果，单次调用不支持。sn-llm 已为当前协议生成的字段（如 Responses 的 `store`、带工具时的 `tool_choice`、思考配置）同样不能覆盖。字段名为不含 NUL 的 UTF-8，不超过 256 字节；extra body 总计不超过 1 MiB。

## 输出

| `--mode` | stdout | 失败时 |
| --- | --- | --- |
| `text`（默认） | 回答正文 | 错误写入 stderr；模型请求工具时打印正文后以错误结束，提示改用 json |
| `json` | 一个 `{"state","message"}` 对象 | 输出 `{"state":"failed","error":{...}}` |
| `events` | NDJSON 事件：`message_start`、`text_delta`、`thinking_delta`、`notice`、`message_end`，最后是 `type=result, schemaVersion=1` 的结果事件，成功时带 `message` | 输出 `status=failed` 的结果事件 |
| `raw` | `{"request","response","stream"}`：最后一次尝试的请求体和 Provider 原始响应（SSE 时为各事件 data 的数组） | 已发出请求时仍输出捕获内容，错误响应中回显的已解析凭据会脱敏 |

成功时 `state` 为 `completed` 或 `requires_action`。后者表示 `message.content` 中含 `toolCall` 块（`stopReason=toolUse`），调用方执行工具后把助手消息和 `toolResult` 追加到请求文件再调用一次。`message` 的字段与会话消息一致，包含 `stopReason`、`usage`、`provider`、`model`。

模型达到输出上限（`stopReason=length`）时，调用以 `output_limit_exceeded` 失败。即使已收到完整的工具参数，也不能据此执行工具。消费 `events` 时以最后的 `result` 为准。

`error` 与 Agent 结果使用同一结构：`code`（如 `invalid_request`、`authentication_failed`、`rate_limited`、`provider_error`、`timeout`）、`phase`、`message`、`retryable`、`httpStatus`、`retryAfterMs`。所有失败的退出码均为 1。

## 传输

- 默认请求 SSE 并在解析后汇总；`--no-stream` 或模型配置 `"compat": {"supportsStreaming": false}` 使用整包响应。Codex Responses 只支持流式。
- `--timeout` 是本次调用含重试的总时限，默认 10m。`--idle-timeout` 是 Provider 无数据上限，默认 90s，整包请求等待响应头时也受此限制。
- 网络错误和可重试 HTTP 状态只在尚未产生任何输出事件时重试，默认最多 3 次，`--attempts 1` 关闭重试。
- `--diagnostics` 与 Agent 相同，只记录请求元数据，不记录提示词和响应正文。

## 从 sn-cli API Profile 迁移

sn-cli 不再直接调用模型 API。原 `type=api` Profile 改写为 `~/.sn/agents/models.json` 中的 provider，凭据用环境变量引用或 `sn-code auth login`：

| sn-cli 字段 | sn-code |
| --- | --- |
| `driver: anthropic-messages` | `api: anthropic-messages` |
| `driver: openai-chat-completions` | `api: openai-completions` |
| `driver: openai-responses` | `api: openai-responses` |
| `driver: openai-codex-responses` | 内置 `openai-codex` provider，先 `sn-code auth login openai-codex` |
| `base_url` / `endpoint` | `baseUrl`（Anthropic 可含 `/v1`，Codex 由内置目录提供） |
| `model` | 模型 `id` |
| `headers` 中的密钥 | provider `apiKey`，Anthropic 自动用 `x-api-key`，其他协议用 `Authorization: Bearer` |
| `parameters.stream: false` | `compat.supportsStreaming: false` 或单次 `--no-stream` |
| `parameters.max_tokens` | 每次调用的 `--max-tokens`；模型 `maxTokens` 是上限 |
| `context.window_tokens` | 模型 `contextWindow` |
| `timeout` | 每次调用的 `--timeout` |

示例（对应原 `api-cc`、`api-cx`、`api-resp`）：

```json
{
  "providers": {
    "bailian-anthropic": {
      "api": "anthropic-messages",
      "baseUrl": "https://ws-guu9tlrmhj23g0fa.cn-beijing.maas.aliyuncs.com/apps/anthropic/v1",
      "apiKey": "${BAILIAN_API_KEY}",
      "models": [{"id": "qwen3.8-2.4t-a95b", "contextWindow": 1048576, "maxTokens": 16384}]
    },
    "bailian": {
      "api": "openai-completions",
      "baseUrl": "https://dashscope.aliyuncs.com/compatible-mode/v1",
      "apiKey": "${BAILIAN_API_KEY}",
      "models": [{"id": "qwen3.8-2.4t-a95b", "contextWindow": 1048576, "maxTokens": 16384}]
    },
    "bailian-resp": {
      "api": "openai-responses",
      "baseUrl": "https://dashscope.aliyuncs.com/compatible-mode/v1",
      "apiKey": "${BAILIAN_API_KEY}",
      "compat": {"supportsStreaming": false},
      "models": [{"id": "qwen3.8-2.4t-a95b", "contextWindow": 1048576, "maxTokens": 16384}]
    }
  }
}
```

原 Profile 名可在 `settings.json` 中保留为别名，`--model` 与 `--profile` 都接受：

```json
{
  "profiles": {
    "api-cc": "bailian-anthropic/qwen3.8-2.4t-a95b",
    "api-cx": "bailian/qwen3.8-2.4t-a95b",
    "api-resp": "bailian-resp/qwen3.8-2.4t-a95b",
    "api-codex": "openai-codex/gpt-5.6-sol"
  }
}
```

sn-cli 侧以普通 CLI Profile 调用本命令，例如 `{"command":"sn-llm","execArgs":[]}`。

## 验证范围

离线测试覆盖三种协议的流式与整包解析、参数映射、extra body 规则、工具调用返回、请求文件和各输出模式，使用本地 HTTP 服务，不访问真实 Provider。真实模型与账号的端到端调用需要显式授权后单独验收。
