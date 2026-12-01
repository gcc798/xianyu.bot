# RAG Phase 11 验收记录

2026-12-01 的自动化验收使用既有隔离 `rag-phase11-*` Compose 栈和名称包含 `_test_` 的临时数据库。没有重启默认运行栈；本轮创建的验证备份位于 `.codex-work/tasks/rag-phase11/`，不属于仓库交付物。

## 已通过

- 空库 Goose 初始化与重复运行幂等，版本为 `202611300019`。
- 基线初始化后隔离旧库 `202611200009 -> 202611300019` 升级，领域表重命名、`trace_context` 和 `token_usage` 列存在。
- `019` PostgreSQL custom-format 备份恢复到空目标库：Goose 版本、关键表、标记数据和 Token 用量列一致。
- 故意在 DDL 后触发错误的升级事务回滚：半成品列未残留；从升级前备份恢复后版本和标记数据保持一致。
- 隔离 Phase 11 新构建 Server/Worker 镜像使用 mock Embedding：登录、文件上传、Outbox 构建任务、Worker 解析发布和带证据授权检索均通过；Server/Worker `/health`、`/ready`、`/metrics` 返回成功。恢复的旧 Worker 仅验证 `/ready`，其 `/metrics` 不作为本次结果。
- 隔离 `_test_` PostgreSQL 与 RabbitMQ 验证客服建议 Outbox 发布确认、客服队列消费、Worker 执行、带证据结果落库、`ready` 状态、Trace 关联字段和 owner 隔离。
- 默认 Compose 和 Milvus Profile 配置解析、Server/Worker 镜像构建、前端 `npm run check` 与 `npm run build` 通过。

## 未宣称通过

- Embedding 是本地 mock，不能证明模型质量、业务 Qrels 或回答 Faithfulness。
- 生产负责人签字、生产备份策略和发布窗口记录属于部署流程，不作为本仓库隔离技术验收条件。
- 真实闲鱼账号授权、人工发送阈值和最终发送事件验收未执行；自动外发仍保持关闭。
