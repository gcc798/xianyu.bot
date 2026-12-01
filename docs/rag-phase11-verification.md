# RAG Phase 11 验收记录

2026-12-01 的自动化验收使用既有隔离 `rag-phase11-*` Compose 栈和名称包含 `_test_` 的临时数据库。没有重启默认运行栈；本轮创建的验证备份位于 `.codex-work/tasks/rag-phase11/`，不属于仓库交付物。

## 已通过

- 空库 Goose 初始化与重复运行幂等，版本为 `202611300019`。
- 基线初始化后隔离旧库 `202611200009 -> 202611300019` 升级，领域表重命名、`trace_context` 和 `token_usage` 列存在。
- `019` PostgreSQL custom-format 备份恢复到空目标库：Goose 版本、关键表、标记数据和 Token 用量列一致。
- 故意在 DDL 后触发错误的升级事务回滚：半成品列未残留；从升级前备份恢复后版本和标记数据保持一致。
- 隔离 Phase 11 新构建 Server/Worker 镜像使用 mock Embedding：登录、文件上传、Outbox 构建任务、Worker 解析发布和带证据授权检索均通过；Server/Worker `/health`、`/ready`、`/metrics` 返回成功。恢复的旧 Worker 仅验证 `/ready`，其 `/metrics` 不作为本次结果。
- 默认 Compose 和 Milvus Profile 配置解析、Server/Worker 镜像构建、前端 `npm run check` 与 `npm run build` 通过。

## 未宣称通过

- 客服建议任务/Trace 组合链路本轮未继续执行。为准备链路而写入隔离 Phase 11 数据库的一条测试商品和一条入站测试消息按操作约束保留，未删除；该库不代表生产数据。
- Embedding 是本地 mock，不能证明模型质量、业务 Qrels 或回答 Faithfulness。
- 生产维护窗口中的备份策略、Milvus/etcd/RustFS 一致性恢复和负责人签字未执行。
- 真实闲鱼账号授权、人工发送阈值和最终发送事件验收未执行；自动外发仍保持关闭。
