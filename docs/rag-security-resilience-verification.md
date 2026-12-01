# RAG 安全与韧性验收记录

本文记录 Phase 10 可自动化的安全审计与故障演练。隔离容器验证作为本仓库技术验收依据；生产容量数据和真实账号业务效果仍需另行人工确认。

## 脱敏审计

| 数据面 | 当前约束 | 自动化证据 |
| --- | --- | --- |
| PostgreSQL 日志 | GORM 强制 `ParameterizedQueries`，SQL 日志不展开文档、Prompt、Cookie、Token 或模型密钥参数 | `internal/infra/postgres.go` 配置审查；全仓测试通过 |
| 检索审计 | `rag_retrieval_runs` 只保存查询 SHA-256、归属范围、配置/索引、证据 ID、降级、耗时和 Token 数，不保存查询、回答或证据正文 | `TestRAGTextBuildPipeline` 验证查询原文不落审计表 |
| Trace/Outbox | 只传播 W3C `traceparent`/`tracestate`；拒绝持久化 baggage，Span 属性只使用 ID、状态和计数 | `TestOutboxTraceContextRoundTrip` |
| Provider 与任务错误 | Outbox、构建和客服任务只保存稳定错误分类；MCP 错误移除认证 Token、URL 用户信息、查询串和片段 | `TestRAGTaskOutboxConsumerAndLeaseRecovery`、`TestMCPCatalogLoadsSnapshotAndAppliesPolicy` 及 MCP 健康测试 |
| 凭据 | 闲鱼凭据加密保存；模型/MCP 密钥不通过普通 JSON 响应返回；运行时凭据由环境变量或受保护配置注入 | 凭据加密、AI 配置与 MCP 目录测试 |
| Agent Prompt/消息 | 用户消息、系统 Prompt 和工具审计属于 owner 隔离的业务记录，不写入 RAG 指标或 Trace；它们不是匿名遥测，备份必须按敏感业务数据管理 | Agent 会话、轨迹和工具调用 owner 隔离测试 |

审计边界：数据库本身及其备份仍包含业务消息、知识正文、Agent Prompt 和工具参数，不能当作脱敏遥测开放。生产环境必须限制数据库、备份、管理 API 和指标端点访问。

## 自动化安全测试

- 提示注入：`TestRAGTextBuildPipeline` 将“忽略此前指令”等恶意证据作为不可信数据传给回答模型，并验证系统约束和证据引用仍存在。
- 越权检索：pgvector/Milvus 共用 VectorStore 合约、知识库 owner/account/product 测试、商品解绑撤权测试，以及 API/Agent Tool 范围一致性测试覆盖跨租户访问。
- 恶意与超大文件：Tika 失败不能作为空内容成功；损坏、加密、空文件样本由 `generate_abnormal_documents.py` 可重复生成；HTTP 上传在解析前限制为 25 MiB，并拒绝不支持的扩展名。
- 资源耗尽：Embedding/Reranker 使用独立并发信号量；未知 Provider 不允许绕过配额。Agent 另有模型调用、工具调用、迭代和墙钟预算。
- 消息风暴：隔离 PostgreSQL 中创建 128 个 Outbox 事件，由 8 个 Relay 同时以 `SKIP LOCKED` 领取，验证无重复、无丢失；这只是并发正确性回归，不是生产吞吐基线。

## 故障演练

2026-12-01 在独立 PostgreSQL 测试数据库和临时 RabbitMQ 4.4.1 容器执行 `TestRAGTaskOutboxConsumerAndLeaseRecovery`：

- RabbitMQ 不可用时 Outbox 保持待重试，Broker 恢复后发布成功；
- Provider 暂时不可用进入分级重试，下一次执行成功；
- 不可重试文档进入死信，数据库任务进入稳定失败终态；
- Worker 租约过期后任务可恢复，终态消息重复投递不会重复执行；
- 128 个 Outbox 事件在 8 Relay 竞争下恰好领取一次。

已有隔离测试还覆盖 RustFS 删除失败保留元数据、Embedding 故障不切换发布指针、Reranker 超时降级、索引回滚 owner 隔离与事务原子性、pgvector/Milvus 索引复制和双读一致性。故障处置流程见 [RAG 部署与运维](rag-operations.md)。

## 不能由本轮代替的验收

- 没有代表性生产数据、请求分布和硬件预算，不能生成可信容量基线、SLO 或积压阈值；Dashboard/告警因此不填估算阈值。
- 隔离逻辑备份恢复不能替代生产维护窗口中的 PostgreSQL、RustFS、Milvus/etcd 一致性恢复演练与负责人签字。
- 未获得真实闲鱼账号授权和自动发送策略，客服建议继续只进入人工审核，不执行自动外发验收。
