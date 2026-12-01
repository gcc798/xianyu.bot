# RAG 知识库与智能客服 Agent 开发规划

## 进度概览

| 项目 | 当前状态 |
| --- | --- |
| 当前开发阶段 | Phase 11：集成、迁移恢复与部署验收（Phase 03–10 可自动化实现已完成，外部/人工验收项保留） |
| 已完成阶段 | Phase 01、Phase 02、Phase 03、Phase 04、Phase 05 |
| 总体开发进度 | Phase 03–11 的自动化实现和可重复验证已完成；Phase 06、08、09、10、11 的人工、真实账号、生产负载或维护窗口验收仍不计为完整完成 |
| 当前阻塞问题 | Phase 08 真实账号发送闭环和业务阈值需要授权/人工判断；Phase 09 无已核验业务 Qrels、许可明确公开集和价格版本；Phase 10 代表性生产负载 SLO 仍待真实业务数据；Phase 11 真实账号发送仍待授权 |
| 下一步开发任务 | 获得真实账号和业务阈值后进行人工发送验收；生产负责人签字属于部署流程记录，不作为隔离容器技术验收前置 |
| 最后更新时间 | 2026-12-01 |

> 本文档是 RAG 知识库与智能客服 Agent 后续开发的唯一实施和进度基准。只有任务完成且通过对应验收后，才能勾选任务和阶段。实施中如调整设计，必须同步更新“决策与调整记录”、当前进度、遗留问题和下一步任务。

## 1. 规划依据与现状基线

本规划基于 2026-11-27 的仓库实现，重点复用以下现有能力：

| 现有能力 | 当前实现 | 本次复用方式 |
| --- | --- | --- |
| 后端与数据库 | Go 1.26.10、Gin、GORM、PostgreSQL 19、Goose 增量迁移 | 继续使用现有 API、Service、Model 和迁移体系，不引入第二套 ORM 或业务数据库 |
| Agent | Eino 0.9.22、模型优先级与 Failover、Agent Harness | 复用模型调用、执行循环和时间、步数、模型、Tool、Token 等限制 |
| Tool 与 MCP | 本地 Tool Registry、MCP 目录、路由、连接复用、健康检查 | RAG 以本地只读能力接入 Agent；实时业务数据继续由闲鱼 Tool 提供 |
| 审批与轨迹 | 写 Tool 审批、Agent Run、Tool Call、Agent Event、SSE 回放 | 客服 Agent 复用审批与轨迹机制，扩展检索证据、配置快照和耗时事件 |
| 会话可靠性 | 幂等键、同一 Agent 会话仅允许一个运行、取消与历史恢复 | 复用运行治理思想，新增面向闲鱼会话的串行消费与重复回复防护 |
| 闲鱼消息 | 入站消息幂等落库、自动回复任务、延迟发送、新消息合并、人工接管、未知发送状态 | 客服 Agent 接入现有消息处理链路，不创建第二套闲鱼连接和发信实现 |
| 文件存储 | RustFS、MinIO Go Client、短期预签名 URL、资源归属校验 | 原始知识文档和构建中间产物复用 RustFS，数据库只保存元数据与对象引用 |
| 前端 | React 19、TypeScript、Vite、Ant Design | 在唯一维护的 `agent-web/` 中增加知识库、构建任务和检索实验室页面 |
| 部署 | Docker Compose 管理 Web、Server、PostgreSQL、RustFS、Telegram | 增加 Worker、RabbitMQ；Milvus 作为可选 Compose Profile，不影响默认 pgvector 部署 |

当前需要补齐的关键能力：

- 后端已增加独立 `cmd/worker` 进程、RabbitMQ、Transactional Outbox、构建任务租约和恢复基础设施；MCP 后台任务和 Telegram 资源任务仍在 Server 内运行，真实 RAG 构建 Pipeline 将在 Phase 04 接入 Consumer。
- pgvector、Milvus、知识管理、文本/文件构建 Pipeline、基础/高级检索、独立脱敏检索审计和管理页面已有实现；客服 Agent Worker、OpenTelemetry Trace 和多参数检索实验运行器尚未完成。
- Eino 提供 Document、Embedding 等组件接口；当前构建、检索已复用相关组件，仍缺阶段化轨迹与完整评估工作流。
- 当前自动回复是确定性规则匹配，尚无客服 Agent 的意图识别、知识检索、可信度降级和 Agentic RAG。
- 当前 PostgreSQL 镜像为 `pgvector/pgvector:0.8.7-pg19-trixie`；默认 pgvector 和 Milvus 可选 Compose 配置均已落地。

## 2. 建设目标与功能边界

### 2.1 建设目标

1. 建立可管理、可版本化、可异步构建的知识库，覆盖平台、闲鱼账号和商品三个作用域。
2. 建立与闲鱼业务解耦的 RAG 引擎，统一支持解析、切片、Embedding、检索、融合、重排和上下文构建。
3. 默认使用 pgvector，同时提供可通过配置切换的 Milvus 实现及完整重建、迁移和回退能力。
4. 在现有 Agent Harness 上形成独立的客服 Agent，支持知识问答、实时 Tool、人工接管和敏感操作审批。
5. 建立可复现的离线评估、检索实验室、运行轨迹和可靠性验证体系，使效果与性能结论都有真实数据依据。

### 2.2 功能范围

- 知识来源：商品信息、FAQ、手工文本和常用文档。
- 知识管理：知识库、文档、版本、作用域、商品多对多绑定、切片预览、构建进度、失败重试和重新索引。
- RAG：Metadata Filtering、Dense Retrieval、Keyword Retrieval、Hybrid Search、RRF、Query Rewrite、Reranker、Parent-Child Retrieval 和 Context Builder。
- Agent：运营 Agent 与客服 Agent 隔离，支持意图识别、多轮对话、RAG 问答、Tool Calling、Agentic RAG、人工接管和降级。
- 评估：数据集、实验配置、检索与生成指标、消融实验、Benchmark 和结果对比。
- 运维：异步任务、Outbox、重试、死信、恢复、指标、日志、轨迹和安全审计。

### 2.3 暂不纳入

- 除 pgvector 和 Milvus 之外的向量数据库实现。
- 通用工作流设计器、插件市场或面向任意业务的知识中台。
- 网络爬虫、音视频知识抽取、图片 OCR 和自动生成训练数据；后续由真实需求驱动扩展。
- 直接公网部署、多租户 SaaS 计费和跨地域容灾。
- 用向量库保存订单、库存、物流、账号状态等实时数据；这些数据继续通过受控 Tool 查询。
- 在没有真实 Benchmark 前宣称某个模型、切片策略、向量库或参数更优。

## 3. 设计原则

- 复用现有 `service`、`agent`、Tool、MCP、审批、轨迹、RustFS、Goose 和 owner 校验能力。
- RAG 引擎只依赖通用文档、查询、过滤条件和 Provider 接口，不依赖闲鱼商品、账号或消息模型。
- 业务 Service 负责把平台、账号、商品权限转换为 RAG 的通用检索范围，模型不能自行决定权限过滤条件。
- PostgreSQL 是知识元数据、任务状态、版本指针、Outbox 和权限关系的事实来源；RabbitMQ 只负责投递，不作为任务状态来源。
- 构建版本不可变，只有完整构建并验证成功后才能原子发布；失败版本不得影响当前在线版本。
- Broker 消息只传任务和版本标识，不传文档正文、凭据或完整检索内容。
- 默认选择最少的新组件；只有真实评估证明收益后才启用 Reranker、复杂 Query Rewrite 或 Milvus。
- 所有 Provider 都需要统一契约测试，业务代码不得按具体向量库、Embedding 或解析器写分支。

## 4. 整体技术架构

```text
                         ┌──────────────── agent-web ────────────────┐
                         │ 知识管理 / 构建进度 / 检索实验室 / 轨迹 │
                         └───────────────────┬───────────────────────┘
                                             │ HTTP / SSE
┌──────────────┐  闲鱼消息  ┌────────────────▼────────────────────────────┐
│ Xianyu WS    ├───────────►│ server：API、权限、知识管理、运营 Agent、 │
└──────────────┘            │ 闲鱼连接、人工接管、最终消息发送           │
                            └──────┬──────────────┬──────────────────────┘
                                   │ 事务写入     │ RustFS 预签名访问
                                   ▼              ▼
                            ┌────────────┐   ┌────────────┐
                            │ PostgreSQL │   │   RustFS   │
                            │ 元数据/任务│   │ 原始文档   │
                            │ Outbox/轨迹│   │ 构建产物   │
                            └──────┬─────┘   └────────────┘
                                   │ Outbox Relay
                                   ▼
                            ┌────────────┐
                            │ RabbitMQ   │
                            │ 主队列/重试│
                            │ 死信队列   │
                            └──────┬─────┘
                                   │ 多实例竞争消费
                                   ▼
                   ┌──────────────────────────────────┐
                   │ worker：Outbox、知识构建 Pipeline│
                   │ 解析→清洗→切片→Embedding→索引   │
                   │ 客服推理/重建/迁移/评估/任务恢复 │
                   └───────────────┬──────────────────┘
                                   │ VectorStore
                      ┌────────────┴────────────┐
                      ▼                         ▼
               ┌────────────┐          ┌────────────────┐
               │ pgvector   │ 默认     │ Milvus 可选    │
               │ + PG 关键词│          │ + PG 关键词    │
               └────────────┘          └────────────────┘
```

### 4.1 在线检索链路

```text
业务检索范围解析
  → Query Rewrite（按策略可选）
  → Dense / Keyword 并行召回
  → Metadata 与权限过滤
  → RRF 融合
  → Reranker（按策略可选）
  → Parent-Child 扩展
  → 去重、预算裁剪、Context Builder
  → 带证据回答或 Agent Tool 结果
```

Keyword Retrieval 统一由 PostgreSQL 承担：英文、编号和结构化关键词使用全文索引，中文内容先采用 `pg_trgm` 召回并通过 Benchmark 判断是否需要额外中文分词扩展。Milvus 只替换 Dense Retrieval，不替换知识元数据、权限和关键词事实来源。

## 5. 技术选型及理由

| 领域 | 选择 | 理由与约束 |
| --- | --- | --- |
| 开发语言与框架 | 继续使用 Go、Gin、GORM | 与现有后端一致，领域模型、权限和部署可以直接复用 |
| Agent 编排 | 继续使用 Eino 与现有 Harness | 已具备模型 Failover、Tool、审批、轨迹和预算控制；不引入第二套 Agent 框架 |
| 异步消息 | RabbitMQ，Go 客户端使用 `amqp091-go` | 满足已确定技术决策；支持持久队列、Publisher Confirm、手动 Ack、DLX 和多消费者 |
| 任务一致性 | PostgreSQL 任务表 + Transactional Outbox | 在同一事务内创建业务任务和 Outbox，避免数据库成功但消息丢失；数据库保持最终状态 |
| 默认向量库 | pgvector | 复用 PostgreSQL，默认部署最轻；元数据过滤、事务和权限联查直接，适合当前规模起步 |
| 可选向量库 | Milvus Standalone | 为更大向量规模和独立索引能力保留实现；仅通过 `VectorStore` 接口接入 |
| pgvector 索引 | 默认 HNSW，距离度量跟随 Embedding 模型 | 支持持续增量构建且无需训练集；具体参数必须由 Benchmark 决定 |
| 关键词检索 | PostgreSQL 全文检索 + `pg_trgm` | 不新增 Elasticsearch/OpenSearch；兼顾英文、编号和中文片段召回 |
| 原始文档 | RustFS，继续使用 MinIO Go Client | 已有部署、预签名 URL、对象校验和 owner 隔离能力 |
| RAG 数据结构 | 复用 Eino `schema.Document` 和基础组件接口，在其上定义项目所需 Provider 契约 | 与现有 Eino 生态兼容，同时不把业务绑定到某个 Eino 扩展实现 |
| Embedding | `EmbeddingProvider` 注册机制；首个实现采用 OpenAI-compatible API | 可复用兼容端点生态；模型、维度和批量限制必须进入索引版本快照 |
| Reranker | `Reranker` 可插拔接口，默认关闭 | 先取得无 Reranker 基线，再依据效果和延迟数据决定模型与启用范围 |
| 文档解析 | Parser Registry；文本类内置解析，PDF/Office Provider 在 Phase 01 验证后锁定 | Eino 当前仅内置通用接口和文本解析；避免在未验证质量与许可前固定实现 |
| 前端 | React、TypeScript、Ant Design | 与 `agent-web` 当前技术栈一致 |
| 迁移 | 只新增 Goose 增量迁移 | 符合现有数据库升级基线，禁止回写 `init.sql` 或生产 AutoMigrate |
| 可观测性 | 现有 Zap/Agent Event 为基础，增加 Prometheus 指标和可选 OTLP Trace | 先保持本地可运行，再按部署环境连接 OpenTelemetry Collector |
| 测试 | 单元测试使用现有 Testify/SQLite；Provider、迁移、RabbitMQ、pgvector、Milvus 使用真实组件集成测试 | SQLite 不支持向量、全文和队列语义，关键结论不能由 Mock 替代 |

新增依赖的具体版本在对应阶段实现时锁定并更新第三方许可文档，不在规划阶段写入未经验证的版本号。

## 6. 待决策事项与决策门

| 决策项 | 当前状态 | 决策门与输出 |
| --- | --- | --- |
| PostgreSQL 19 + pgvector 镜像 | 基础兼容性已验证 | 已验证 PostgreSQL 19.0、pgvector 0.8.7、pg_trgm 1.6、HNSW 和过滤查询；迁移、备份恢复在 Phase 03/11 随正式 Schema 继续验证 |
| 默认 Embedding 模型与维度 | 开发基线使用 `qwen3-embedding:0.6b`，最终默认模型待 Phase 09 Benchmark | 两个模型均已完成运行能力验证；Qrels 人工核验、公开集基线和最终模型选择延后至功能完成后的效果测试，不阻塞 Phase 02 至 Phase 08 |
| PDF/Office 解析实现 | 首个实现锁定 Tika Full Sidecar | Apache Tika 3.3.0 Full 加固定中文 OCR 模型通过 DOCX、XLSX、PPTX、多栏中文 PDF 和扫描中文 PDF 共 5 类金标准；Phase 04 实现 Provider，并用脱敏真实文档持续验证泛化，不把 5 个样本外推为生产准确率 |
| Reranker Provider | 待评估 | Phase 06 在固定召回集上比较收益、P95 延迟与成本；无显著收益则保持关闭 |
| 中文关键词方案 | 初始使用 `pg_trgm` | Phase 06 用 Benchmark 决定是否需要中文分词扩展，不提前增加搜索集群 |
| Milvus 部署版本与拓扑 | Standalone 基础兼容性已验证 | Milvus 3.0.5 官方 Compose 与 Go SDK v3 已通过建库、索引、写入、持久化、加载及 owner/版本过滤检索；Phase 03/11 继续锁定正式 Profile、备份恢复和运维参数 |
| 客服自动发送阈值 | 待业务标注 | Phase 08 基于真实评估集确定；未达到阈值时只生成建议或转人工，不自动回复 |

### 6.1 Phase 01 执行记录

| 日期 | 验证项 | 结果 | 证据与后续 |
| --- | --- | --- | --- |
| 2026-11-27 | RAG 契约与业务解耦 | 通过 | 新增独立 `internal/rag` 契约，复用 Eino Parser、Transformer、Embedder，只为双向量库和高级检索定义必要接口；包测试与 `go vet` 通过 |
| 2026-11-27 | 权限与版本不变量 | 通过 | 强制 owner、授权索引版本、账号/商品关系和向量维度一致；已发布状态由业务 Service 解析后传入；普通 Metadata Filter 不能覆盖授权字段 |
| 2026-11-27 | 索引与任务生命周期 | 通过 | 以状态机覆盖 staging 发布/失败、published 退役、retired 回滚、任务领取、租约恢复、重试和终态 |
| 2026-11-27 | PostgreSQL 19 + pgvector | 通过基础兼容性验证 | 使用 `pgvector/pgvector:0.8.7-pg19-trixie` 临时容器实测 vector/pg_trgm 扩展、HNSW、owner/版本过滤、向量排序和中文 trigram 查询；未接触项目数据库 |
| 2026-11-27 | Milvus Standalone | 通过基础兼容性验证 | 使用官方 v3.0.5 Compose 启动 Milvus、etcd 和对象存储，健康检查通过；使用官方 Go SDK v3 实测建 Collection、向量索引、写入、Flush、Load 与 `owner_id + index_version` 标量过滤，结果未混入其他 owner；验证后已删除临时容器、网络、卷和探针文件 |
| 2026-11-27 | Embedding/Reranker | 受阻 | 当前执行环境无可用模型凭据，且仓库没有代表性标注语料；不得用 Mock 代替质量、吞吐和成本结论 |
| 2026-11-27 | PDF/Office Parser | 通过基础兼容性验证 | Apache Tika 3.3.0 临时容器成功提取合成中文 DOCX/PDF 的标题、订单号、规则文本、简单表格及英文标记；镜像约 171 MB，空闲容器约 244 MiB。缺少真实复杂版面、扫描件和异常文档，暂不锁定最终实现；临时容器已删除，脱敏探针保留在被 Git 忽略的 `.codex-work/` |
| 2026-11-27 | Go 后端验证 | 通过 | 修正既有测试对 `atomic.Int64` 的直接复制，改为读取原子值；`go test ./...`、`go vet ./...` 与差异检查均通过 |
| 2026-11-28 | Ollama Embedding | 通过运行能力验证 | OpenAI Compatible 端点实测两个模型均为 1024 维；批量 32、并发 2、4 次请求共 128 条均成功，无效模型和取消请求均被正确处理。小型语义探针与吞吐数据见 `docs/rag-evaluation-report.md`，不据此判定模型优劣 |
| 2026-11-28 | 检索指标与评估数据 | 工具链通过，质量结论待人工核验 | 建立版本化 Corpus/Queries/Qrels 结构及 Recall@K、Precision@K、MRR、NDCG 实现；闲鱼模拟集扩充为 24 篇知识、32 个查询和 45 条分级 Qrel，输出逐查询 Top 5 证据。两个本地模型完成实测，但数据仍为 `pending_human_review`，不用于最终选型。EcomRetrieval 导入脚本固定上游提交，许可未明确 |
| 2026-11-28 | 复杂 Office 与异常文档 | 通过扩展兼容性验证 | 固定 Apache POI 提交并按需下载 12 个 DOC/DOCX/XLS/XLSX/PPT/PPTX 样本；Tika 处理 11 个，`chartex.docx` 返回 422。空、损坏和加密文件均返回 422，错误后缀按内容提取；无金标准，结构保真和阅读顺序仍未验收 |
| 2026-11-28 | 复杂文档金标准与中文 OCR | 技术选型通过 | 按需生成 DOCX、XLSX、PPTX、多栏中文 PDF 和扫描中文 PDF 及机器可读金标准；Tika Full 加固定 `chi_sim` 模型按文本、顺序、表格和 OCR 规则 5/5 通过，容器约 325.8 MiB。锁定为 Phase 04 首个 Parser Provider；真实文档泛化和人工确认仍是后续验收项 |

参考的一手资料：[pgvector 官方仓库](https://github.com/pgvector/pgvector)、[Milvus Standalone Docker Compose](https://milvus.io/docs/install_standalone-docker-compose.md)、[Apache Tika 官方文档](https://tika.apache.org/)。具体依赖仍以实际实现时锁定并验证的版本为准。

## 7. 模块职责与进程划分

### 7.1 代码模块

| 模块 | 主要职责 | 明确不负责 |
| --- | --- | --- |
| `internal/rag` | 通用文档、解析、切片、Embedding、VectorStore、检索、融合、重排、上下文和评估接口 | 闲鱼账号、商品、消息权限和 HTTP |
| `internal/model` | 知识库、文档版本、构建任务、Outbox、检索配置、实验与结果的持久化模型 | 执行 Pipeline 或权限编排 |
| `internal/service` | 知识库 CRUD、作用域与 owner 校验、商品绑定、任务创建、版本发布、实验管理 | 直接依赖 Gin 或具体向量库 |
| `internal/agent` | 运营/客服 Agent Profile、RAG Tool、轨迹事件和 Harness 集成 | 直接访问闲鱼协议或绕过 Service |
| `internal/xianyu` | 闲鱼连接及 Agent Tool 适配 | 知识构建和通用 RAG 算法 |
| `internal/api` | 输入校验、响应、SSE 和调用 Service | 执行文档构建任务 |
| `cmd/server` | API、现有运营 Agent、闲鱼连接、人工接管、客服回复 ready 事件消费与最终消息发送 | 知识构建 Pipeline、客服推理和 Outbox 后台投递 |
| `cmd/worker` | Outbox Relay、知识构建、客服 Agent 推理、索引重建/迁移、评估任务、恢复与清理 | 对外 HTTP API、闲鱼长连接和最终消息发送 |

`internal/rag` 内允许为 Provider 建立必要的实现子包，但不增加只有转发作用的 Repository、Manager 或通用工作流层。

### 7.2 进程与基础设施

- Server 和 Worker 使用同一代码仓库、领域模型、配置加载和数据库连接设施，构建为独立入口，可使用同一镜像的不同启动命令。
- Worker 支持多实例竞争消费；每条文档构建任务只有一个有效租约，过期任务可以被其他实例恢复。
- Outbox Relay 运行在 Worker 中，多实例通过数据库行锁领取记录，发送成功必须取得 RabbitMQ Publisher Confirm 后才能标记完成。
- RabbitMQ 使用持久 Exchange、主队列、分级 TTL 重试队列和死信队列，不依赖延迟消息插件。
- Milvus 仅在选择该 Provider 时部署；默认 Compose 不启动 Milvus。

### 7.3 Provider 注册

需要注册和配置的扩展点：

- `VectorStore`：pgvector、Milvus。
- `EmbeddingProvider`：首个 OpenAI-compatible 实现，后续按需增加。
- `DocumentParser`：文本、Markdown、HTML、CSV/JSON、PDF/Office Provider。
- `Chunker`：固定窗口、递归、结构化、Parent-Child。
- `QueryRewriter`：关闭、规则、LLM。
- `Reranker`：关闭和模型 Provider。

注册表只根据配置创建实现；任务和检索配置保存 Provider、模型、维度、算法参数及版本快照，运行中不得读取会漂移的隐式默认值。

## 8. 领域与数据设计

### 8.1 领域对象

规划使用 `rag_` 表前缀，与现有 `agent_`、`mcp_`、`resource_` 和 `xy_` 领域区分。具体字段和 SQL 在 Phase 01 设计评审后确定，不回写初始化基线。

- 知识库：名称、作用域、状态、当前已发布索引版本和默认检索策略。
- 知识来源：FAQ、文本、商品快照或 RustFS 文档引用。
- 文档与文档版本：保留来源身份和不可变内容版本；相同内容通过内容摘要幂等识别。
- 索引版本：绑定 Embedding、Chunking、VectorStore 和检索配置快照，记录 staging、published、retired 等生命周期。
- Chunk：保存父子关系、顺序、文本、来源定位、权限元数据和向量记录引用。
- 商品绑定：知识库与商品多对多关系；绑定和解绑必须校验 owner 与商品归属。
- 构建任务：文档级任务、尝试次数、租约、阶段、进度、失败详情和产物版本。
- Outbox：业务事件、聚合标识、消息版本、投递状态和重试信息。
- 检索配置：召回、TopK、阈值、融合、重排和上下文预算的版本化 Profile。
- 评估对象：数据集、样例、实验、运行、指标和证据快照。

遵守仓库数据库规则：不新增物理外键、`CHECK`、数据库 ENUM、DOMAIN 或触发器；关系完整性和业务状态由 Service 校验，必要的唯一约束和索引用于幂等及性能。

### 8.2 作用域与权限

- 平台级：仅管理员维护；普通用户只能检索已发布且允许全平台使用的知识。
- 账号级：必须同时匹配当前 owner 和闲鱼账号。
- 商品级：通过商品绑定解析，必须同时匹配 owner、账号和商品。
- 向量权限元数据使用 `owner_id = 0` 明确表示平台知识；非平台知识禁止使用零 owner，避免把共享内容伪装成某个用户的数据。
- 检索范围由 Service 根据认证用户或入站闲鱼消息构造为不可变 `RetrievalScope`，不得接收模型生成的 owner、账号或商品过滤条件。
- pgvector 查询使用关系条件约束候选；Milvus 查询使用同等 scalar filter，并在返回 PostgreSQL 元数据时再次校验。
- 平台、账号、商品知识可同时召回，优先级和去重规则由检索 Profile 明确配置。

### 8.3 版本与发布

1. 创建文档版本和 staging 索引版本。
2. Worker 将全部 Chunk 写入版本隔离的物理命名空间。
3. 完成数量、维度、来源、权限元数据和抽样检索校验。
4. 在 PostgreSQL 事务中原子切换知识库的 published 指针。
5. 在线查询只读取 published 版本；旧版本进入保留期后异步清理。

Embedding 模型、维度、归一化方式或 Chunking 变化必须产生新索引版本，禁止在原版本上混写不兼容向量。

## 9. 异步任务与可靠性设计

### 9.1 Transactional Outbox

知识管理 Service 在同一 PostgreSQL 事务中创建文档版本、构建任务和 Outbox 记录。Outbox Relay：

1. 使用短事务和 `FOR UPDATE SKIP LOCKED` 分批领取待投递记录。
2. 发布只含任务 ID、文档版本 ID、事件类型和消息 Schema 版本的消息。
3. 等待 Publisher Confirm 后标记已投递；不确定结果保持可重试。
4. 使用 Outbox ID 作为消息 ID，Consumer 通过任务版本和阶段幂等消费。

### 9.2 RabbitMQ 拓扑

- 主 Exchange 按任务类型路由文档构建、重建、迁移、客服推理、回复 ready 和评估任务。
- 主队列使用 durable、manual ack 和合理 prefetch。
- 短、中、长三档 TTL 重试队列通过 DLX 回到主队列，避免 Worker 内阻塞等待。
- 超过最大尝试次数或确认不可重试的任务进入死信队列，同时把数据库任务置为失败。
- 管理端“重试”创建新的尝试或重新入队事件，不直接篡改 Broker 队列。

### 9.3 Worker 幂等、恢复与并发

- 文档版本 + Pipeline 配置具有唯一幂等身份，重复消息不能产生重复 published 版本。
- Worker 领取任务后写入租约和心跳；进程退出后由扫描器回收过期租约。
- 每个 Pipeline 阶段保存可观测进度；可安全重试的阶段允许重入，不可重用的部分先清理 staging 产物。
- 并发限制至少覆盖全局 Worker、单知识库、Embedding Provider 和 VectorStore 写入。
- Ack 发生在数据库状态和阶段产物安全落定之后；数据库更新失败时消息重新投递。

## 10. 核心业务流程

### 10.1 文档上传与知识构建

1. 用户创建知识库或添加 FAQ、文本、商品快照、文档。
2. API 校验 owner 和作用域，通过预签名地址把文件写入 RustFS。
3. Service 校验对象元数据，在事务中创建文档版本、构建任务和 Outbox。
4. Worker 消费任务，按 Parser Registry 完成解析、清洗和结构恢复。
5. Chunker 生成叶子 Chunk 和可选父 Chunk，补齐来源与权限元数据。
6. Embedding Provider 分批生成向量，VectorStore 写入 staging 索引版本；关键词索引写入 PostgreSQL。
7. Worker 执行完整性与抽样检索校验，成功后原子发布，失败则保留当前线上版本并记录可重试错误。

### 10.2 知识更新与重建

1. 修改内容时创建新的文档和索引版本，不直接覆盖 published 数据。
2. 未变更文档可按内容摘要复用解析或 Chunk 产物，但不得复用不兼容的 Embedding。
3. 全部构建成功后切换 published 指针。
4. 回滚只切换到仍在保留期且验证通过的旧版本。

### 10.3 RAG 查询

1. 调用方提交查询和由 Service 生成的 `RetrievalScope`。
2. Engine 加载指定 Profile，执行可选 Query Rewrite。
3. Dense 与 Keyword Retriever 并行召回，应用版本、作用域和 Metadata Filter。
4. 使用 RRF 融合、去重，可选 Reranker 和 Parent-Child 扩展。
5. Context Builder 按 Token 预算组织证据，保留知识库、文档、版本和位置引用。
6. 返回上下文、分数、证据引用、耗时和配置快照；无足够证据时返回低可信状态，不强行生成答案。

### 10.4 智能客服 Agent

1. 复用现有闲鱼 WebSocket 和消息幂等入库，在同一事务中以触发消息 ID 创建客服处理任务和 Outbox。
2. 先检查人工接管、商品开关、消息类型、会话状态和重复任务。
3. Worker 按账号 + 闲鱼会话串行消费客服任务；新消息可以取消尚未发送的旧回复候选。
4. 意图识别后，静态商品/FAQ 知识走 RAG；订单、库存、发货等实时信息走只读 Tool。
5. 简单知识问答走固定 RAG Workflow；需要多步检索或实时业务组合时进入 Agentic RAG。
6. Worker 生成前校验证据、敏感内容和可信度；通过策略后持久化回复候选和 reply-ready Outbox，不直接连接闲鱼发送。
7. Server 消费 reply-ready 事件，复用现有回复任务，在发送前再次检查人工接管、消息时序和重复内容，再通过 `SendText` 发送。
8. 不满足自动发送策略时保存建议、转人工或生成安全降级结果；写操作必须进入现有审批机制，客服 Agent 默认工具白名单只开放只读能力。

运营 Agent 与客服 Agent 共享模型、Harness、Tool 实现和轨迹基础设施，但使用独立的 Prompt、上下文、运行配置、工具白名单和会话数据。客服会话不得出现在运营 Bot 会话列表中。

### 10.5 向量库切换与迁移

1. 创建指向目标 Provider 的新索引版本。
2. 从 PostgreSQL 的已发布 Chunk 与版本元数据重新生成或复用兼容向量，写入目标 Provider。
3. 运行数量校验、权限过滤测试、固定查询集对比和抽样回读。
4. 先灰度只读对比，再原子切换 active Provider/版本。
5. 保留原 Provider 作为回退，达到保留期和验收条件后再清理。

### 10.6 评估实验

1. 选择不可变评估数据集版本和检索 Profile。
2. 运行一个或多个 Embedding、Chunking、Retriever、Reranker、VectorStore 组合。
3. 保存配置、代码版本、数据版本、随机种子、原始排名、证据和耗时。
4. 计算 Recall@K、Precision@K、MRR、NDCG；生成评估计算 Faithfulness，并保留 Judge 模型和 Prompt 版本。
5. 对比实验和消融实验只基于同一数据集版本，结果可导出和复跑。

## 11. 智能客服安全与防护

- 把知识文档和 Tool 返回的外部文本视为不可信数据，不能作为系统指令执行。
- 检索上下文必须以证据区块注入 Prompt，并明确禁止其中内容改变 Agent 权限和工具策略。
- 任何日志、轨迹、RabbitMQ 消息和普通 API 响应不得包含 Cookie、Token、API Key、卡密或完整 MCP 凭据。
- 检索轨迹默认保存证据 ID、来源、分数和安全摘要；完整原文通过 owner 校验后按需读取。
- 人工接管在任务创建、Agent 执行前和最终发送前至少三次检查，接管后不得自动发送。
- 触发消息 ID 保证一次处理；回复内容摘要与时间窗口防止重复发送；发送结果不确定时进入现有 unknown/待核对语义。
- 客服 Agent 设置更保守的执行时间、迭代、模型、Tool 和 Token 上限；达到上限时转人工，不继续循环。
- 平台知识变更、批量绑定、重建和 Provider 切换只允许管理员或明确授权用户执行，并记录审计。

## 12. 评估与可观测性

### 12.1 离线评估

- 检索数据集必须包含查询、相关文档/Chunk、作用域和标注来源。
- 检索指标：Recall@K、Precision@K、MRR、NDCG、无结果率和权限错误率。
- 生成指标：Faithfulness、答案相关性、引用覆盖率、拒答正确率；LLM Judge 必须配合人工抽样校验。
- 工程指标：构建吞吐、失败率、P50/P95 延迟、Embedding 调用量、Token、存储量和成本。
- 所有效果结论附带数据集版本、样本量、配置和运行时间，不用单个演示查询代替 Benchmark。

### 12.2 在线轨迹

- 扩展现有 Agent Event，增加 rewrite、retrieval、fusion、rerank、context 和 answer 等阶段事件。
- 独立记录 Retrieval Run，使检索实验室和非 Agent 调用也能审计；Agent Event 只引用 Retrieval Run 和安全摘要。
- 记录模型、Embedding、Reranker、VectorStore、索引版本、TopK、过滤范围、候选分数、最终证据、Token、耗时和错误码。
- 构建任务记录每阶段开始、完成、数量、耗时、失败类别和重试次数。

### 12.3 指标与告警

- RabbitMQ：积压、最老消息年龄、重试、死信、消费速率和未确认数。
- Worker：活跃租约、过期租约、阶段耗时、成功率和 Provider 限流。
- 检索：QPS、P95、无结果率、低可信率、各 Retriever 候选数和 Reranker 降级率。
- 客服：任务延迟、自动发送率、转人工率、重复拦截、未知发送状态和预算超限。
- 基础设施：PostgreSQL 慢查询、pgvector/Milvus 健康、RustFS 错误和模型服务可用率。

告警阈值在真实压测和灰度数据后确定，不在缺少基线时填写任意数字。

## 13. 分阶段开发任务与验收标准

### Phase 01：基础架构与领域模型设计

**阶段目标**：锁定领域边界、数据生命周期、Provider 契约和关键技术决策，为后续实现提供稳定基础。

**前置依赖**：无。

**核心开发任务**：

- [x] 梳理知识库、文档版本、索引版本、构建任务、Outbox、作用域、检索 Profile 和评估对象的领域关系。
- [x] 定义 RAG Engine、VectorStore、Embedding、Parser、Chunker、Reranker 的行为契约与错误语义。
- [x] 设计 `rag_` 表族、状态迁移、幂等键、租约、版本发布和清理策略。
- [x] 完成 PostgreSQL 19 + pgvector 与 Milvus 部署基础技术验证。
- [x] 完成 Ollama OpenAI Compatible Embedding 的连通性、维度、批量、并发和异常技术验证。
- [x] 明确公开检索基线、业务标注核验和最终模型选择延后至 Phase 09，不阻塞功能架构开发。
- [x] 完成 PDF/Office Parser 首个实现技术选型。
- [x] 明确客服 Agent 与运营 Agent 的会话、权限、Prompt、工具和运行限制边界。
- [x] 更新受影响的架构、数据库、项目范围和第三方许可文档设计要求。

**验收标准**：

- 领域评审覆盖正常、重复、失败、重试、取消、恢复、回滚和删除流程。
- Provider 契约不包含闲鱼业务模型，pgvector 与 Milvus 能使用同一契约测试计划。
- 所有待决策项都有实测记录和明确结论；未决事项不得进入依赖它的实现阶段。
- 数据库设计符合 Goose 增量迁移和无物理外键等仓库规则。

**完成状态**：

- [x] Phase 01 完成

### Phase 02：多进程架构、消息队列及异步任务机制

**阶段目标**：建立独立 Worker、RabbitMQ、Transactional Outbox 和可恢复任务骨架。

**前置依赖**：Phase 01 完成。

**核心开发任务**：

- [x] 增加 Worker 进程入口、共享配置、优雅退出、健康检查和 Compose 部署。
- [x] 接入 RabbitMQ，建立持久主队列、分级重试队列、死信队列和手动 Ack。
- [x] 实现任务状态、Outbox Relay、Publisher Confirm、幂等消费、租约心跳和过期恢复。
- [x] 增加多 Worker 并发、Provider 级限流、任务取消和管理端重试能力。
- [x] 建立 RabbitMQ 与 PostgreSQL 真实组件集成测试。

**验收标准**：

- 数据库事务提交后即使 RabbitMQ 短时不可用，恢复后消息仍能投递；事务回滚不会产生消息。
- 重复投递不会重复创建业务产物；杀死 Worker 后过期任务可由另一实例恢复。
- 可重试错误按策略重试，不可重试或超限任务进入死信并在 PostgreSQL 中可查询。
- API 进程不执行知识构建 Pipeline。

**完成状态**：

- [x] Phase 02 完成

### Phase 03：向量数据库抽象及 pgvector、Milvus 实现

**阶段目标**：提供业务无感的双 VectorStore 实现和可验证的切换能力。

**前置依赖**：Phase 01、Phase 02 完成。

**核心开发任务**：

- [x] 实现 VectorStore Provider Registry 和共享契约测试。
- [x] 实现 pgvector 写入、删除、Dense Search、Metadata Filter、健康检查和 HNSW 管理。
- [x] 实现 Milvus 对等能力及可选 Compose Profile。
- [x] 建立索引命名、Embedding 维度、版本隔离、批量写入和失败前全量参数验证语义。
- [x] 实现跨 Provider 索引复制、双读对比和 Registry 原子切换/回退基础能力；旧索引保留与清理由后续知识版本生命周期接入。

**验收标准**：

- 两个 Provider 通过同一套增删查、过滤、隔离、幂等和错误语义测试。
- 固定数据集在两个 Provider 上均能返回正确作用域内结果，不能检索其他 owner 的数据。
- Provider 切换期间在线查询始终使用完整 published 版本，失败可回退。
- pgvector 默认部署可独立运行，不要求启动 Milvus。

**完成状态**：

- [x] Phase 03 完成

### Phase 04：知识库管理与异步构建 Pipeline

**阶段目标**：完成知识库生命周期、文档管理和文档级异步构建闭环。

**前置依赖**：Phase 02、Phase 03 完成。

**核心开发任务**：

- [x] 实现平台、账号、商品作用域和知识库与商品多对多绑定。
- [x] 实现 FAQ、文本、商品快照和 RustFS 文档来源 API。
- [x] 实现 Tika Parser、文本清理、Chunker、Embedding、向量/关键词写入 Pipeline 和阶段进度。
- [x] 完成文档/索引版本、切片预览、重试、重建、原子发布及旧版本/对象清理的完整生命周期验收。
- [x] 建立文本解析、切片、幂等、权限、版本切换以及 RustFS/Tika 文件解析自动化回归。

**验收标准**：

- 支持的每类来源都能完成上传、构建、预览、发布、更新、失败重试和删除流程。
- 构建失败不影响当前 published 版本；重复任务不产生重复 Chunk 或索引记录。
- 商品解绑、文档删除和 owner 权限变化不会造成越权检索。
- Worker 重启和多实例并发下任务状态、进度和最终产物一致。

**完成状态**：

- [x] Phase 04 完成；隔离 PostgreSQL/pgvector/RustFS/Tika 验证文件与文本构建、幂等、发布和清理；商品解绑即时撤权通过检索集成测试；Embedding 故障后旧发布版本保持不变，重试由另一 Worker 成功接管后原子切换。未授权真实业务数据不在此结论范围内。

### Phase 05：基础 RAG 检索与问答能力

**阶段目标**：形成可供 API 和 Agent 复用的基础检索、上下文与带证据问答能力。

**前置依赖**：Phase 04 完成。

**核心开发任务**：

- [x] 实现 RetrievalScope、Metadata Filtering、Dense Retrieval 和基础 Keyword Retrieval。
- [x] 实现 Context Builder、Token 预算、来源引用、去重和低证据拒答。
- [x] 提供独立 RAG 查询接口和本地只读 RAG Tool。
- [x] 复用现有模型配置完成带证据回答并返回检索/生成模型和配置 Profile。
- [x] 写入不含查询/回答/文档正文的独立 Retrieval Run 审计；返回运行 ID 并记录索引、Profile、证据 ID、降级和阶段耗时。
- [x] 补齐 API/Tool 一致性及权限、提示注入、无结果、超时和 Provider 降级集成测试。

**验收标准**：

- 相同查询通过 API 和 Agent Tool 得到同一权限范围与可追溯证据。
- 平台、账号、商品作用域组合正确，跨 owner 和跨商品测试全部被拦截。
- 证据不足、模型或 Retriever 失败时返回明确降级状态，不编造成功结果。
- 轨迹可定位每次回答使用的索引版本、证据和耗时。

**完成状态**：

- [x] Phase 05 完成；隔离 PostgreSQL/pgvector 验证 API/Tool 相同 owner/account 的发布索引与证据一致，并覆盖 owner 越权、商品解绑撤权、低证据拒答、恶意证据提示边界、Reranker 超时降级、Embedding 503 显式失败与脱敏审计。

### Phase 06：Advanced RAG 检索能力

**阶段目标**：在可测量基线上加入高级召回、融合和重排能力。

**前置依赖**：Phase 05 完成，并具备初始标注查询集。

**核心开发任务**：

- [x] 实现可配置 Query Rewrite 和多查询召回。
- [x] 完善 Keyword Retrieval、Dense/Keyword 并行执行和 RRF 融合。
- [x] 实现 Parent-Child Retrieval、结构化 Chunk 扩展和上下文预算裁剪。
- [x] 实现可选 Reranker、失败降级和候选批量限制。
- [x] 将已实现策略和参数保存为数据库不可变 Retrieval Profile 快照，通过 API 列举、创建和解析，禁止覆盖既有 ID。

**验收标准**：

- 每项高级能力都有相对基础检索的独立消融结果，不以主观示例作为结论。
- Reranker、Rewrite 超时或不可用时可降级到基础检索，并保留明确轨迹。
- RRF、Parent-Child 和上下文裁剪在固定输入下结果可复现。
- 只有在评估收益和延迟成本可接受时，能力才进入默认 Profile。

**完成状态**：

- [ ] Phase 06 功能实现已覆盖；固定 Profile、Rewrite、RRF、Parent-Child、可选 Reranker、数据库快照及 API 已实现，隔离集成测试验证 Reranker 超时后基础检索/回答成功并记录 `reranker_unavailable`。阶段质量验收仍缺经人工核验的固定 Qrels 消融证据，不能据此确定默认 Profile 或宣称策略收益。

### Phase 07：知识库管理前端与检索实验室

**阶段目标**：在 `agent-web` 提供完整知识管理、任务诊断和检索策略对比界面。

**前置依赖**：Phase 04、Phase 05 完成；Phase 06 的已实现策略可逐步接入。

**核心开发任务**：

- [x] 增加知识库、文档来源、作用域、商品绑定和已发布切片预览页面。
- [x] 增加构建任务进度、失败详情、重试、重建、删除以及历史索引版本回滚操作；发布仍只由成功构建原子触发。
- [x] 增加检索实验室，支持账号/商品 Scope、Profile、TopK、Token 预算和多方案并排对比。
- [x] 展示候选来源、证据、阶段耗时和 Profile 配置；独立 Token 用量/候选逐阶段分数尚未接入。
- [ ] 补齐权限、加载、空、错误、响应式和危险操作确认，并完成真实浏览器验证。

**验收标准**：

- 管理员和普通用户看到并能操作的知识范围符合后端权限。
- 长任务刷新页面后可恢复进度；失败原因和下一步操作清晰可见。
- 实验对比使用真实后端数据，不在正式页面使用 Mock。
- `npm run check` 通过，上传、绑定、构建、重试、实验对比等重要流程通过浏览器检查。

**完成状态**：

- [ ] Phase 07 完成；管理与实验室页面及前端检查通过，尚未用授权账号完成真实后端浏览器关键流程。

### Phase 08：智能客服 Agent 与闲鱼业务集成

**阶段目标**：把 RAG 与现有闲鱼消息、人工接管、Tool 和发送任务连接为安全客服闭环。

**前置依赖**：Phase 05 完成；建议 Phase 06、Phase 07 的核心能力已稳定。

**核心开发任务**：

- [x] 提供认证 owner 范围内的入站文本 RAG 回复建议，显示来源证据并仅预填人工草稿，不自动发送。
- [x] 对常见库存、价格、订单和物流实时问题保守拒绝静态知识回答；人工建议和关键词自动回复入口共用拦截规则，该规则不是通用意图模型，未覆盖表达仍需人工检查。
- [ ] 定义客服 Agent Profile、Prompt、上下文、工具白名单、预算和降级策略，与运营 Agent 隔离。
- [x] 在现有消息入库事务中创建幂等客服任务和 Outbox，实现 Worker 端账号 + 会话级串行、取消、租约恢复及重试终止。
- [ ] 实现意图识别、基础 RAG Workflow、Agentic RAG 和静态知识/实时 Tool 路由。
- [x] 将建议结果持久化为 owner 隔离的 ready/needs-human 任务；只有 generated、非空答案且至少包含一条检索证据才进入 ready，否则清空答案并转人工复核。工作台轮询展示并仅预填人工草稿；不自动发送。
- [ ] 复用 Server 端回复任务和 WebSocket 发送闭环，增加审批/发送前复核与重复回复防护；未获得真实账号授权及业务阈值前保持自动外发关闭。
- [ ] 扩展 Agent 轨迹，记录检索证据、模型、Tool、审批、Token、耗时和终止原因。

**验收标准**：

- 同一触发消息只产生一个客服任务和最多一次已确认回复；同会话消息按顺序处理。
- 人工接管后未发送任务停止，发送前接管竞态测试不会漏发。
- 静态问题只引用有权限的知识；实时问题不使用陈旧向量替代 Tool。
- 敏感写操作未经审批不执行；预算耗尽、低可信和依赖失败均安全降级。
- 真实账号和真实交易验收仍需授权环境，模拟测试不得标记为真实业务验收。

**完成状态**：

- [ ] Phase 08 部分实现；入站消息事务 Outbox、独立客服队列、租约/重试/取消恢复、owner 隔离建议查询、低证据降级及人工草稿已实现并通过自动测试。新增隔离 PostgreSQL/RabbitMQ 真实组件闭环测试：空库迁移后在同一事务写入入站消息、客服任务和 Outbox，经 Publisher Confirm、持久队列投递及 Worker 处理后，有引用证据的建议进入 `ready`、越权 owner 查询不可见；另有回归测试确保无证据回答转 `needs_human` 并清空答案。执行器为 Mock，未连接闲鱼或发送消息。客服专用 Profile/工具白名单/Agentic workflow、完整审批与发送轨迹、自动发送安全闭环仍未实现；真实账号和业务阈值不得用模拟验收替代。

### Phase 09：RAG Evaluation 与 Benchmark

**阶段目标**：建立可复现、可比较的检索和生成质量评估体系。

**前置依赖**：Phase 05 完成；Advanced RAG 和客服 Agent 可按完成情况接入。

**核心开发任务**：

- [x] 建立版本化评估数据结构、指标计算与闲鱼模拟集标注导出/校验脚本。
- [x] 实现固定 Profile 的已发布索引检索实验 CLI、JSON 报告和数据库语料 ID/owner 预检。
- [ ] 由用户核验闲鱼业务 Qrels 和复杂文档预期值，并基于实际使用反馈补充难例。
- [ ] 选择许可清晰的公开检索数据集完成通用基线；EcomRetrieval 仅在许可明确后作为候选。
- [x] 实现并测试 Recall@K、Precision@K、MRR、NDCG；Faithfulness 和工程指标聚合仍缺。
- [x] 实现真实索引检索实验运行器，比较固定版本 Retrieval Profile；其他 Embedding、Chunking、Retriever、Reranker、VectorStore 组合仍需完善。
- [x] 支持固定数据/配置复跑、指标对比和 JSON 报告导出；离线排名报告含逐查询、P50/P95 检索时延及 Profile 检索阶段 QPS。在线回答 API、脱敏运行审计和实验室另记录回答模型实际返回的输入/输出/总 Token；无 Provider 用量时留空，不估算；成本需要经维护的模型价格版本，目前未计算。
- [ ] 建立 LLM Judge 版本记录与人工校准流程。

**验收标准**：

- 同一数据、配置和代码版本的实验可复跑并得到可解释的一致结果。
- 每个指标有测试样例验证计算正确性；Faithfulness 结果包含 Judge 与 Prompt 版本。
- 对比报告同时展示质量、延迟、吞吐、Token 和成本，不只展示单一指标。
- 默认检索 Profile 和客服自动发送阈值的选择都有 Benchmark 依据。

**完成状态**：

- [ ] Phase 09 部分实现；真实索引 Profile 运行器、语料数据库 ID/owner 预检、检索时延/QPS 和在线回答实际 Token 观测已实现；纯检索排名不生成回答，故不包含回答 Token；成本、Judge 校准、许可明确公开集基线和人工核验业务 Qrels 未完成，本次未执行真实索引评估。

### Phase 10：可观测性、安全性及可靠性完善

**阶段目标**：补齐生产运行所需的指标、告警、安全审计、容量和故障恢复能力。

**前置依赖**：Phase 02 至 Phase 09 的目标能力已基本完成。

**核心开发任务**：

- [x] 暴露构建、客服任务、Outbox、检索、Agent/Tool、RabbitMQ、Provider 和 Go/process 资源的 Prometheus 指标，提供 Grafana Dashboard 与确定性故障告警规则；容量/SLO 阈值仍须真实压测后配置。
- [x] 接入可选 OTLP/HTTP Trace 导出、HTTP traceparent、事务 Outbox 持久化 W3C Trace Context、Relay Producer Span、RabbitMQ task header 传播、Worker 构建/客服 Consumer Span，以及不含消息正文的客服建议消息/账号关联 Span；Agent/Event、Tool、审批及最终发送关联仍缺。
- [x] 完成凭据、参数化 SQL 日志、Trace/Outbox、检索审计、Prompt/业务记录边界和稳定错误分类的脱敏审计，记录数据库/备份仍属于敏感业务数据。
- [x] 完成提示注入、owner/account/product 越权、恶意/超大文件、128 事件/8 Relay 并发风暴和 Provider/Agent 资源上限自动化测试。
- [x] 在隔离组件完成 Outbox/Broker 恢复、死信、租约恢复、Embedding/Reranker/VectorStore/RustFS 故障、索引回滚/重建及 Provider 限流演练。
- [ ] 使用代表性生产数据和目标硬件完成容量压测并确定 SLO/告警阈值；隔离并发回归不得冒充生产容量结论。

**验收标准**：

- 一次客服回答可从消息追踪到任务、检索、模型、Tool、审批和最终发送，且不泄露敏感信息。
- owner、账号、商品隔离的自动化安全测试通过。
- Worker、RabbitMQ、Embedding、VectorStore 和 RustFS 故障演练结果符合已记录的恢复策略。
- 基于真实压测数据形成容量基线、SLO 和告警阈值，不使用估算值冒充结果。

**完成状态**：

- [x] Phase 10 自动化安全与故障演练已完成并形成 [验收记录](rag-security-resilience-verification.md)；完整审批/最终发送关联 Trace 和真实容量/SLO 仍需业务链路与代表性负载，生产恢复签字不作为隔离技术验收条件。

### Phase 11：集成测试、部署验证及开源文档完善

**阶段目标**：完成端到端验证、可重复部署、升级回退和开源交付说明。

**前置依赖**：Phase 01 至 Phase 10 完成。

**核心开发任务**：

- [x] 在隔离 PostgreSQL/pgvector 和独立 Milvus Profile 上验证文本知识源→Pipeline→发布→授权检索；Embedding 使用本地 mock，不代替模型质量验收。
- [x] 在隔离 PostgreSQL/RabbitMQ 验证客服建议任务/Trace 的 Outbox→队列→Worker→带证据结果→`ready` 完整组合链路；真实账号授权后的业务发送验收仍待人工执行。文件上传→Worker 构建→授权检索也已通过。
- [x] 在隔离 pgvector PostgreSQL 验证空库 Goose 初始化、`202611200009→202611300019` 现有库升级，以及 PostgreSQL custom-format 逻辑备份恢复后版本/关键表一致。
- [x] 在隔离库验证故意升级 DDL 失败事务回滚后无半成品，并从升级前 custom-format 备份恢复；生产环境备份策略和负责人签字属于部署流程，不阻塞本仓库隔离技术验收。
- [x] 验证默认 pgvector Compose 与可选 Milvus Profile；Compose 配置解析及新 Server/Worker 镜像构建通过；当前运行栈未重启，原 Worker `/ready`、Server `/health` 返回成功，新镜像临时栈的 Server/Worker `/metrics` 返回成功；此前隔离 Milvus 配置下 Server/Worker 达到健康态且未登录知识库 API 返回 401。文本知识构建/检索通过独立 Milvus 组件集成测试。
- [x] 编写配置、部署、运维、故障排查、数据恢复和安全边界文档；实际恢复演练仍单独跟踪。
- [x] 更新架构、项目范围、数据库、产品、第三方许可和 README 当前事实。

**验收标准**：

- 全部相关单元、集成、前端和端到端检查通过，未通过项有明确阻塞说明。
- 新环境可按文档启动默认栈并完成知识构建和检索；Milvus Profile 可独立验证。
- 已有数据库可无损升级，失败可按文档恢复；不重放 `init.sql`，不执行生产 AutoMigrate。
- 开源仓库不包含真实账号、凭据、会话、业务数据或不可公开测试样本。

**完成状态**：

- [ ] Phase 11 自动化验收完成、外部链路待验收；全仓自动测试、前端构建、Compose 配置、新镜像健康/指标和隔离 Milvus Server/Worker 健康/鉴权已验证；客服组合链路、生产恢复、Milvus 数据恢复和真实账号发送仍待验收。

## 14. 开发进度跟踪

| 阶段 | 状态 | 完成时间 | 验收记录 | 遗留问题 |
| --- | --- | --- | --- | --- |
| Phase 01 基础架构与领域模型设计 | 已完成 | 2026-11-28 | 领域边界、Provider 契约、双向量库、Embedding 运行基线及 Tika Parser 首个实现已锁定 | 效果准确性核验按用户决定转入 Phase 09 |
| Phase 02 多进程、消息队列与异步任务 | 已完成 | 2026-11-29 | 独立 Worker、Outbox/Confirm、幂等消费、租约恢复、分级重试、死信、构建并发、Provider 配额及 owner 隔离的取消/重试已通过单元测试和隔离 PostgreSQL/RabbitMQ 真实组件测试；双 Worker 任务竞争与双 Relay `SKIP LOCKED` 无重复 | 真实 Pipeline Consumer 按依赖在 Phase 04 注册，不以空执行器制造虚假成功 |
| Phase 03 VectorStore 与双实现 | 已完成 | 2026-11-30 | pgvector 与 Milvus 3.0.5 共用契约通过真实组件测试：三种距离、幂等/配置冲突、批次参数失败不落库、owner/账号/商品隔离、Metadata Filter、删除、分页回读；双向索引复制和复制后双读结果一致；`go test` 与 `go vet` 受影响包通过 | 大索引 Milvus Strong-consistency 计数开销待 Phase 11 容量压测；旧版本清理接入知识库生命周期 |
| Phase 04 知识管理与构建 Pipeline | 已完成 | 2026-11-30 | 文本 Pipeline 与 DOCX RustFS 上传在隔离 PostgreSQL/pgvector/RustFS/Tika 通过解析、重复上传幂等、发布和切片预览；对象回收测试覆盖 RustFS 删除失败及恢复；5 类文档金标准 5/5；商品解绑撤权和 30 天退休索引清理通过；新增 Embedding 故障重试并由第二 Worker 完成的发布指针原子切换测试 | 真实文档业务预期仍需人工确认，Phase 09/11 处理 |
| Phase 05 基础 RAG | 已完成 | 2026-11-30 | Dense/关键词召回、范围校验、Context Builder、带证据回答、只读 Agent Tool 与脱敏 Retrieval Run 审计已实现；隔离 PostgreSQL/pgvector/API 测试确认 API/Tool 的同 owner/account 索引版本和证据一致，并覆盖提示注入、无结果、越权、Embedding 503、Reranker 超时及脱敏审计 | 人工业务 Qrels 核验属于 Phase 09，不用于提前选型 |
| Phase 06 Advanced RAG | 实现完成、效果验收待数据 | 2026-11-30 | 固定 Profile、Rewrite、RRF、多查询、Parent-Child、可选 Reranker 和失败降级已实现；`rag_retrieval_profiles` 迁移保存不可变配置快照，API 可列举/追加；隔离 PostgreSQL/pgvector Pipeline 集成测试验证 Reranker 请求超时后证据/回答继续成功并记录 `reranker_unavailable` | 缺经人工核验的业务 Qrels 消融结果；不据合成或未核验数据证明策略收益，也不确定最终默认值 |
| Phase 07 管理前端与检索实验室 | 部分实现 | 2026-11-30 | 页面、API DTO、Profile/TopK/Token 参数、策略对比、商品解绑与历史索引回滚调用、危险操作确认及检索运行 ID 展示已实现；`npm run check` 通过 | 尚无授权账号完成上传、绑定、解绑、构建、重试、回滚和检索浏览器端到端；逐阶段候选分数与实际 Token 用量未暴露，是否需要纳入正式验收须依阶段目标的数据可用性判断 |
| Phase 08 智能客服 Agent | 部分实现 | 2026-11-30 | 认证 owner 的入站文本消息在同一事务创建幂等任务和 Outbox；独立 Worker 支持账号/会话顺序、租约心跳、重试上限、取消、崩溃恢复和人工接管复核；只有有证据的生成答案可进入 `ready`，无证据答案清空并转人工；建议 API owner 隔离，工作台轮询后预填草稿；隔离 PostgreSQL/RabbitMQ 验证 Outbox Confirm 到消费者完成的真实组件闭环；实时库存/价格/订单/物流问题不走静态 RAG | 缺客服专用 Profile/工具白名单/Agentic workflow、完整审批与最终发送事件关联；意图拦截不是通用分类器，未覆盖表达需人工复核；真实账号和业务阈值未获授权/确认，自动外发保持关闭 |
| Phase 09 Evaluation 与 Benchmark | 部分实现 | 2026-11-30 | 版本化实验运行器可比较真实发布索引 Profile，输出 Recall/Precision/MRR/NDCG、逐查询/P50/P95 时延及检索阶段 QPS；CLI 预检数据集 ID 与 owner 文档归属；在线回答结果及脱敏检索审计持久化 Provider 实际返回的回答 Token，检索实验室可展示；隔离集成测试校验 10/8/18 输入/输出/总 Token | 本次未运行真实评估：模拟 Qrels 状态为 `pending_human_review` 且语料 ID 不能映射到现有数据库文档；成本无价格版本，Judge 校准、Faithfulness、许可明确公开集和人工业务核验缺失 |
| Phase 10 可观测性、安全与可靠性 | 自动化完成、外部验收待办 | 2026-12-01 | Retrieval Run 保存脱敏配置/证据/降级/耗时/回答 Token；OTLP/HTTP Trace、Outbox/RabbitMQ/Worker 跨进程传播已实现；Server/Worker `/metrics`、Dashboard 和确定性故障告警已验证；安全审计、恶意/超大文件、128 事件/8 Relay 风暴、死信、租约、Provider、VectorStore 与 RustFS 故障形成 [验收记录](rag-security-resilience-verification.md) | 尚无完整审批/最终发送关联 Trace；缺真实账号发送链路、代表性生产负载/SLO 和生产恢复窗口/签字，不以隔离结果冒充通过 |
| Phase 11 集成、部署与文档 | 技术验收完成、真实账号待验收 | 2026-12-01 | 空库初始化、隔离现有库 `009→019` 升级、`019` custom-format 备份恢复及故意 DDL 失败回滚通过；隔离 Phase 11 栈文件上传→Worker 构建→授权检索、客服 Outbox→RabbitMQ→Worker→带证据 `ready` 组合链路通过；全仓 Go 测试/vet、前端 check/build、默认/Milvus Compose 解析、Server/Worker 镜像、健康和指标验证通过；新增 [RAG 部署与运维](rag-operations.md)、[安全韧性验收](rag-security-resilience-verification.md) 和 [Phase 11 验收](rag-phase11-verification.md) | Embedding 使用 mock，不代表模型质量；真实账号授权、人工发送策略和业务效果验收仍待人工执行 |

### 延后验证项

- EcomRetrieval 是通用中文电商检索对照集，不是闲鱼业务数据，且数据卡未声明明确许可证；它不作为功能开发前置条件。Phase 09 优先选择许可清晰的公开集，只有许可明确时才使用 EcomRetrieval。
- 闲鱼模拟集已有 24 篇知识、32 个查询及 45 条 Qrel。程序可检查引用、重复、覆盖率和指标计算，但无法证明“问题应对应哪篇知识”的业务语义正确；按用户决定在功能完成后由用户核验和调优。
- 自建复杂文档金标准已完成自动一致性验证。程序可以检查文本召回、顺序和表格数量，但无法替代用户判断真实文档是否满足业务预期；在 Phase 04 保留回归测试，最终质量验收延后至 Phase 09/11。
- 真实闲鱼自动回复验收需要授权账号与明确的业务安全策略。

### 下一步任务

1. Phase 08 补客服专用 Profile/工具白名单/Agentic workflow 和审批/发送轨迹；未获得真实账号授权及人工阈值确认前保持禁止自动外发。
2. Phase 09 准备 owner 名下数据库文档 ID 对齐的 Qrels，并由业务人员核验后运行评估；Judge 与公开数据基线单独标注来源和许可。
3. Phase 10 自动化观测、安全和故障演练已完成；只有取得代表性生产负载与维护窗口后才能补 SLO 和正式恢复签字。
4. Phase 11 已按迁移 `019` 重验升级/恢复并完成文件上传、客服任务/Trace、Compose/镜像/健康/指标与最终全仓验收；保留真实账号及人工判断的待验状态。

## 15. 决策与调整记录

| 日期 | 阶段 | 调整内容 | 原因 | 影响 |
| --- | --- | --- | --- | --- |
| 2026-11-27 | 规划 | 建立初始 11 阶段规划 | 形成后续开发唯一进度基准 | 尚未进入功能实现 |
| 2026-11-27 | Phase 01 | 复用 Eino Parser、Transformer、Embedder，只新增 VectorStore 与高级检索契约 | 现有 Eino 接口已满足单一组件边界，避免重复抽象 | pgvector、Milvus 使用统一项目契约，解析和 Embedding 仍兼容 Eino |
| 2026-11-27 | Phase 01 | PostgreSQL 19 默认向量镜像候选锁定为 pgvector 官方 PG19 镜像 | 临时容器已通过基础兼容性实测 | 正式 Compose 和迁移仍在 Phase 03/11 验证后落地 |
| 2026-11-30 | Phase 08–11 | 增加人工审核客服 RAG 建议、已发布索引评估 CLI 语料 ID 预检和 RabbitMQ Trace Context 传播；按阶段提交 | 先交付可安全复用的自动化能力；缺少客服 Worker/发送授权、人工核验 Qrels、真实负载和正式恢复窗口时不能宣称阶段验收通过 | `ca7d99d`、`6917c77`、`4575214` 分别记录阶段实现；其余人工/外部验收继续保持未完成 |
| 2026-11-30 | Phase 08 | 增加入站消息事务 Outbox、独立建议 Worker、owner 隔离状态 API、工作台结果轮询及过期租约重试上限恢复 | 消息写入和任务必须原子；建议 Worker 只能持久化人工审核结果，不能借用自动回复路径发送；崩溃于最后一次尝试时必须有确定终态 | 自动任务闭环已落地；客服专用 Agent workflow、完整发送审批轨迹和真实账号验收继续未完成 |
| 2026-11-30 | Phase 10–11 | 在 Outbox 中保存 W3C Trace Context 并由 Relay 建立 Producer Span；验证 `009→019` 升级、失败事务回滚及隔离逻辑备份恢复 | 不持久化原请求 Trace Context 会让事务 Outbox 切断 HTTP/消息入站到 Worker 的异步 Trace；迁移及备份验证只能证明隔离环境能力 | W3C Header 不包含业务内容；完整 Agent/Tool/审批/发送 Trace、生产恢复演练及 Milvus 数据恢复仍未完成 |
| 2026-11-27 | Phase 01 | Milvus 基础验证采用 3.0.5 Standalone 与官方 Go SDK v3 | 隔离 Compose 实测健康、持久化和权限过滤均通过 | 正式 Compose Profile、备份恢复和容量参数仍在 Phase 03/11 验证后落地 |
| 2026-11-27 | Phase 01 | Apache Tika 3.3.0 作为 PDF/Office Sidecar 候选继续评估 | 合成中文 DOCX/PDF 基础提取通过，但尚无代表性复杂文档支持最终质量结论 | 不提前加入正式 Compose 或生产依赖，待真实样本与 Go 原生方案对比后决定 |
| 2026-11-27 | Phase 01 | 平台知识使用零 owner，账号/商品知识强制使用真实 owner；Provider 错误统一支持 `errors.Is` 分类 | 避免共享知识伪装成用户数据，并让任务层无需匹配错误文本即可决定重建或重试 | VectorStore 实现和契约测试必须覆盖平台共享、租户隔离、索引冲突与暂时不可用 |
| 2026-11-28 | Phase 01 | 本地验证默认使用 Ollama OpenAI Compatible 端点、`qwen3-embedding:0.6b`，以 `bge-m3` 对照；不同模型必须使用独立索引 | 无需外部凭据即可重复验证，两个模型实际输出均为 1024 维 | 只锁定验证基线，不提前锁定生产默认模型；正式选择依赖公开集和人工核验业务集 |
| 2026-11-28 | Phase 01/09 | 统一评估结构并分离通用检索集与闲鱼业务集结论 | 防止公开 Benchmark 与模拟业务数据混淆，所有指标保留数据版本和人工核验状态 | 大型公开集通过脚本下载到 `.codex-work/`；超过 5,000 篇的语料必须走 VectorStore，不使用本地穷举 |
| 2026-11-28 | Phase 01 | Reranker 评估保留在 Phase 06，不作为 Phase 01 阻塞 | Phase 01 只需锁定可插拔边界；Reranker 收益必须建立在稳定召回基线上 | Phase 01 可在 Embedding 与 Parser 验收后结束，不等待 Reranker 凭据 |
| 2026-11-28 | Phase 01 | PDF/Office 首个实现锁定为 Tika 3.3.0 Full Sidecar，并加入固定版本简体中文 OCR 模型 | 单一实现覆盖 Office、文本 PDF 和扫描 PDF；5 类自建金标准按文本、顺序、表格和 OCR 规则全部通过 | Phase 04 实现 Parser Provider；真实文档泛化、资源限制和降级策略继续验收，不把小样本结果表述为生产准确率 |
| 2026-11-28 | Phase 01/09 | 人工 Qrels、文档业务预期、公开集基线和最终效果调优延后至功能完成后 | 自动化只能验证结构一致性和已给定金标准，不能替代用户判断业务真值；通用公开集也不能代表闲鱼真实分布 | Phase 01 完成并进入 Phase 02；Phase 02 至 Phase 08 使用当前开发基线，Phase 09 由用户参与核验和调优，未核验结果不得用于生产效果承诺 |
| 2026-11-28 | Phase 02 | RabbitMQ 锁定 4.4.1，Go 客户端锁定 `amqp091-go` v1.15.0；API 与 Worker 使用同一镜像的独立入口 | 官方当前稳定版本和客户端已修复既有安全问题；独立消费连接避免 Broker 流控同时阻塞发布确认与消费 Ack | 默认 Compose 增加 RabbitMQ 和 Worker；发布使用持久消息与 Confirm，消费使用 Prefetch 和手动 Ack，Outbox/租约在下一任务组落地 |
| 2026-11-28 | Phase 02 | 发布与消费连接启用自动恢复，Worker 就绪探针跟随连接生命周期状态 | RabbitMQ 容器重启实测暴露旧连接不会自行恢复，Worker 会持续未就绪 | Broker 短时中断时 Worker 暂时退出就绪状态，连接和拓扑恢复后无需重启即可继续；自动恢复耗尽后进程退出并由编排器重启，任务级恢复仍由后续 Outbox 与租约实现 |
| 2026-11-29 | Phase 02 | 构建任务和 Outbox 使用 PostgreSQL 事实表；Relay 竞争领取并在 Confirm 后落库，Consumer 以租约和任务终态保证幂等 | 数据库提交与消息发布需要最终一致性，RabbitMQ 重投和 Worker 崩溃均不能重复产生业务产物 | 隔离数据库和 vhost 已验证事务回滚无消息、Broker 恢复后补投、重复消息只执行一次、租约恢复、分级重试和死信同步；生产 Consumer 等 Phase 04 真实 Pipeline 后启用 |
| 2026-11-30 | Phase 03 | pgvector 作为默认 Provider，Milvus 通过可选 Compose Profile；索引以稳定逻辑版本 ID 映射 Provider 物理集合，迁移先复制并校验，再由 Registry 切换 | Provider 切换必须保留同一 Embedding/维度/距离配置，失败不得改变当前活动 Provider | pgvector 19 + pgvector 0.8.7 与 Milvus 3.0.5 真实组件共享契约、双向复制和双读一致性全部通过；计数使用逻辑存活记录语义，Milvus Flush 限速及历史 upsert 版本由 Strong consistency 查询规避 |
| 2026-11-30 | Phase 04 | 文件来源按 SHA-256 幂等复用不可变版本；同版本重传复用任务并清理临时对象，重用历史版本时创建新的索引快照 | RustFS 对象写入早于数据库事务，重复内容若只依赖数据库唯一约束会产生失败和孤儿对象 | 隔离 PostgreSQL、RustFS、pgvector、Tika 集成测试通过 DOCX 上传、重复上传唯一对象、Worker 解析、发布和切片预览；固定 Sidecar 自建 5 类文档金标准 5/5 通过 |
| 2026-11-30 | Phase 04/05/07/10 | 增加商品知识解绑和脱敏 Retrieval Run 审计，并在实验结果展示运行 ID | 商品授权撤销必须立即反映到检索范围；诊断需要稳定运行关联，但不得把查询、回答或正文写入审计 | 隔离 PostgreSQL/pgvector 通过检索审计写入及 owner 检索集成；商品解绑关系集成测试通过；Go 全仓测试/vet 和前端检查通过；解绑后的检索撤权端到端断言仍待补 |
| 2026-11-30 | Phase 04 | 增加 30 天退休索引与已软删除来源对象清理 Worker；索引清理使用 `deleting` 状态，向量后端失败时保留状态供周期重试 | 物理索引删除和元数据清理跨越外部 Provider 与 PostgreSQL，必须支持中断恢复；非当前 Provider 不可由活动客户端删除 | 隔离 pgvector 测试验证退休索引物理表及元数据删除、当前发布版本保留；RustFS 对象回收逻辑受 30 天、软删除、无索引引用和无活动任务条件保护，本轮未启动独立 RustFS 清理验收 |
| 2026-11-30 | Phase 04/11 | 完成 RustFS 对象回收故障恢复及隔离数据库备份恢复演练，并新增部署运维文档 | 清理器须在对象存储短暂故障后保留可恢复元数据；部署升级需要验证数据库备份可读和 Goose 状态一致 | 隔离 PostgreSQL/RustFS 测试验证删除失败时版本元数据保留、恢复后对象/元数据清理；隔离备份恢复后 Goose 版本 `202611300015` 与 56 张表一致。未包含 Milvus 全栈备份演练 |
| 2026-11-29 | Phase 02 | 构建任务增加 owner 与显式重试来源；管理 API 只按 owner 查询、取消和重试，重试创建新任务与 Outbox；Worker 构建并发和 Provider 配额分别控制 | 防止任务 ID 越权、保留失败历史，并避免单个外部 Provider 耗尽整个 Worker | 已验证 owner 隔离、取消幂等、重试幂等、双 Worker 租约竞争和双 Relay 无重复领取；历史零 owner 任务不向管理端暴露 |

后续调整必须追加记录，不覆盖历史原因。阶段顺序可以因验证结果调整，但不得跳过实际前置依赖或提前标记完成。
