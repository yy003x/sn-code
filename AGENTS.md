# sn-code

独立的 Go 编程 AI 工具，以固定 Pi 源码基线为行为参考，见 UPSTREAM.md。
遇到具体 Go 移植问题可参考 mozi-code，不整体搬入它的其他产品和服务层。
独立管理配置、认证和会话。
TUI、ACP、print 和 JSON 复用 internal/application/agent 的同一个 AgentSession，不建立第二套循环。
本仓构建两个命令：sn-code 只提供 TUI 与 Agent；sn-llm（cmd/sn-llm → interfaces/llm → application/call）只发单次模型请求，不执行工具、不写会话，不得引用 Agent、TUI、MCP 或工具包。
两者只经 internal/infrastructure/ai 的 Client.Complete 请求模型，客户端由 auth.Store.Client() 统一装配，共用 ~/.sn/agents 的模型配置与凭据；协议适配不在入口或用例层重复实现。
sn-cli 只以外部命令启动本仓命令。
核心运行不依赖 Node；TS 扩展兼容、完整 Pi RPC/SDK、server 本期不实现。
用户目录为 ~/.sn/agents，可由 SN_CODE_AGENT_DIR 覆盖。
项目 MCP 必须显式信任；凭据只归本产品所有，不进入源码、日志或发布包。

源码修改使用文件编辑工具；不要修改其他仓库，不提交或推送，除非用户要求。
构建 make build；相关测试 go test ./internal/<层>/<包>；跨层变更 make check。
格式化 make fmt。安装变更运行 make build 和 sh scripts/check-install.sh。
测试使用临时 HOME 和 agent 目录，不读取用户凭据，不请求真实模型，除非已获明确授权。
没有真实模型/账号验证的能力须如实标明，不用假 Provider 代替端到端验收。
行为范围和暂缓能力维护在 docs/compatibility.md，不在多处建立重复设计清单。

## 目录骨架

本节与 sn-cli 共用，两仓修改时保持一致。

- `cmd/<bin>/` 只做装配，不写业务逻辑。
- `internal/interfaces/` 放 CLI、TUI、ACP 等入口，只负责解码输入、调用用例和编码输出。
- `internal/application/` 放用例编排与会话、认证等流程。
- `internal/infrastructure/` 放文件、进程、网络、Provider 等 IO 适配。
- `internal/domain/` 放无 IO 的纯类型和规则，没有内容时不建。
- `internal/testkit/` 只供测试使用，产品代码不得引用。
- 依赖只能指向右侧：interfaces → application → infrastructure → domain；同层可以互相引用，禁止反向。
- 包整体迁移并保留原名；只有重名、名称与职责不符或与所在目录重复时才改名，紧耦合的同职责包可以合并。
