import {
  Alert,
  App,
  Button,
  Empty,
  Form,
  Input,
  InputNumber,
  Modal,
  Progress,
  Select,
  Space,
  Spin,
  Table,
  Tabs,
  Tag,
  Typography,
  Upload,
} from "antd";
import type { TableColumnsType } from "antd";
import type { UploadFile } from "antd";
import { useCallback, useEffect, useMemo, useState } from "react";
import { accountsApi } from "../../api/accounts";
import { useAuth } from "../../app/AuthContext";
import { productsApi } from "../../api/products";
import { ragApi } from "../../api/rag";
import type { XianyuAccount } from "../../models/account";
import type { Product } from "../../models/product";
import { ADMIN_AUTHORITY_ID } from "../../models/auth";
import type {
  RAGBuildTask,
  RAGChunkPreview,
  RAGDocument,
  RAGKnowledgeBase,
  RAGIndexVersion,
  RAGRetrievalProfile,
  RAGSearchResult,
} from "../../models/rag";
import styles from "../../styles/page.module.css";
import { formatDateTime } from "../../utils/format";

const taskStateColor: Record<RAGBuildTask["status"], string> = {
  queued: "processing",
  running: "processing",
  succeeded: "success",
  failed: "error",
  cancelled: "default",
};

const taskStateLabel: Record<RAGBuildTask["status"], string> = {
  queued: "排队中",
  running: "构建中",
  succeeded: "已完成",
  failed: "失败",
  cancelled: "已取消",
};

const sourceTypeLabel: Record<RAGDocument["sourceType"], string> = {
  faq: "FAQ",
  text: "文本",
  product_snapshot: "商品快照",
  file: "文件",
};

type KnowledgeBaseForm = {
  scope: "account" | "product" | "platform";
  accountId?: number;
  productIds?: number[];
  name: string;
  description?: string;
};

type SourceForm = {
  sourceType: "faq" | "text";
  title: string;
  content: string;
};

type FileForm = { title?: string };

type SearchForm = {
  accountId: number;
  productId?: number;
  query: string;
  profileId: string;
  topK: number;
  tokenBudget: number;
};

export function Component() {
  const { message, modal } = App.useApp();
  const { session } = useAuth();
  const isAdmin = session?.user.authorityId === ADMIN_AUTHORITY_ID;
  const [knowledgeBases, setKnowledgeBases] = useState<RAGKnowledgeBase[]>([]);
  const [selectedID, setSelectedID] = useState<number>();
  const [documents, setDocuments] = useState<RAGDocument[]>([]);
  const [tasks, setTasks] = useState<RAGBuildTask[]>([]);
  const [indexVersions, setIndexVersions] = useState<RAGIndexVersion[]>([]);
  const [accounts, setAccounts] = useState<XianyuAccount[]>([]);
  const [products, setProducts] = useState<Product[]>([]);
  const [selectedProducts, setSelectedProducts] = useState<Product[]>([]);
  const [snapshotProductID, setSnapshotProductID] = useState<number>();
  const [searchProducts, setSearchProducts] = useState<Product[]>([]);
  const [searchResult, setSearchResult] = useState<RAGSearchResult>();
  const [comparisonResults, setComparisonResults] = useState<RAGSearchResult[]>([]);
  const [retrievalProfiles, setRetrievalProfiles] = useState<RAGRetrievalProfile[]>([]);
  const [chunkPreview, setChunkPreview] = useState<RAGChunkPreview[]>([]);
  const [previewOpen, setPreviewOpen] = useState(false);
  const [previewLoading, setPreviewLoading] = useState(false);
  const [searchError, setSearchError] = useState("");
  const [searching, setSearching] = useState(false);
  const [loading, setLoading] = useState(true);
  const [detailLoading, setDetailLoading] = useState(false);
  const [error, setError] = useState("");
  const [detailError, setDetailError] = useState("");
  const [createOpen, setCreateOpen] = useState(false);
  const [sourceOpen, setSourceOpen] = useState(false);
  const [fileOpen, setFileOpen] = useState(false);
  const [fileList, setFileList] = useState<UploadFile[]>([]);
  const [selectedFile, setSelectedFile] = useState<File>();
  const [saving, setSaving] = useState(false);
  const [knowledgeForm] = Form.useForm<KnowledgeBaseForm>();
  const [sourceForm] = Form.useForm<SourceForm>();
  const [fileForm] = Form.useForm<FileForm>();
  const [searchForm] = Form.useForm<SearchForm>();
  const scope = Form.useWatch("scope", knowledgeForm);
  const accountID = Form.useWatch("accountId", knowledgeForm);
  const searchAccountID = Form.useWatch("accountId", searchForm);

  const selected = useMemo(
    () => knowledgeBases.find((knowledgeBase) => knowledgeBase.ID === selectedID),
    [knowledgeBases, selectedID],
  );

  const loadKnowledgeBases = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const result = await ragApi.knowledgeBases();
      setKnowledgeBases(result);
      setSelectedID((current) =>
        result.some((item) => item.ID === current) ? current : result[0]?.ID,
      );
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : "知识库加载失败");
    } finally {
      setLoading(false);
    }
  }, []);

  const loadDetail = useCallback(async (knowledgeBaseID: number) => {
    setDetailLoading(true);
    setDetailError("");
    try {
      const [sourceRows, taskRows, versionRows] = await Promise.all([
        ragApi.documents(knowledgeBaseID),
        ragApi.tasks(knowledgeBaseID),
        ragApi.indexVersions(knowledgeBaseID),
      ]);
      setDocuments(sourceRows);
      setTasks(taskRows);
      setIndexVersions(versionRows);
    } catch (cause) {
      setDetailError(cause instanceof Error ? cause.message : "知识库内容加载失败");
    } finally {
      setDetailLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadKnowledgeBases();
    void ragApi
      .profiles()
      .then(setRetrievalProfiles)
      .catch(() => setRetrievalProfiles([]));
    void accountsApi.list({ page: 1, pageSize: 100 }).then((result) => setAccounts(result.list));
  }, [loadKnowledgeBases]);

  useEffect(() => {
    if (selectedID) void loadDetail(selectedID);
  }, [selectedID, loadDetail]);

  useEffect(() => {
    if (!selected || selected.scope !== "product" || !selected.accountId) {
      setSelectedProducts([]);
      setSnapshotProductID(undefined);
      return;
    }
    let active = true;
    void productsApi
      .list({ page: 1, pageSize: 100, accountId: selected.accountId })
      .then((result) => {
        if (active) setSelectedProducts(result.list);
      })
      .catch(() => {
        if (active) setSelectedProducts([]);
      });
    return () => {
      active = false;
    };
  }, [selected]);

  const hasActiveTasks = tasks.some(
    (task) => task.status === "queued" || task.status === "running",
  );
  useEffect(() => {
    if (!selectedID || !hasActiveTasks) return;
    const timer = window.setTimeout(() => void loadDetail(selectedID), 2500);
    return () => window.clearTimeout(timer);
  }, [selectedID, hasActiveTasks, tasks, loadDetail]);

  useEffect(() => {
    if (scope !== "product" || !accountID) {
      setProducts([]);
      return;
    }
    let active = true;
    void productsApi
      .list({ page: 1, pageSize: 100, accountId: accountID })
      .then((result) => {
        if (active) setProducts(result.list);
      })
      .catch(() => {
        if (active) setProducts([]);
      });
    return () => {
      active = false;
    };
  }, [scope, accountID]);

  useEffect(() => {
    if (!searchAccountID) {
      setSearchProducts([]);
      return;
    }
    let active = true;
    void productsApi
      .list({ page: 1, pageSize: 100, accountId: searchAccountID })
      .then((result) => {
        if (active) setSearchProducts(result.list);
      })
      .catch(() => {
        if (active) setSearchProducts([]);
      });
    return () => {
      active = false;
    };
  }, [searchAccountID]);

  const searchKnowledge = async (input: SearchForm) => {
    setSearching(true);
    setSearchError("");
    setSearchResult(undefined);
    try {
      const result = await ragApi.search({
        accountId: input.accountId,
        productId: input.productId,
        query: input.query.trim(),
        topK: input.topK,
        tokenBudget: input.tokenBudget,
        profileId: input.profileId,
      });
      setSearchResult(result);
    } catch (cause) {
      setSearchError(cause instanceof Error ? cause.message : "检索失败");
    } finally {
      setSearching(false);
    }
  };

  const compareProfiles = async (input: SearchForm) => {
    setSearching(true);
    setSearchError("");
    setComparisonResults([]);
    try {
      const results = await Promise.all(
        retrievalProfiles.map((profile) =>
          ragApi.search({
            accountId: input.accountId,
            productId: input.productId,
            query: input.query.trim(),
            topK: input.topK,
            tokenBudget: input.tokenBudget,
            profileId: profile.ID,
          }),
        ),
      );
      setComparisonResults(results);
    } catch (cause) {
      setSearchError(cause instanceof Error ? cause.message : "检索策略对比失败");
    } finally {
      setSearching(false);
    }
  };

  const createKnowledgeBase = async (input: KnowledgeBaseForm) => {
    setSaving(true);
    try {
      const knowledgeBase = await ragApi.createKnowledgeBase({
        scope: input.scope,
        accountId: input.scope === "platform" ? undefined : input.accountId,
        name: input.name.trim(),
        description: input.description?.trim() ?? "",
      });
      if (input.scope === "product") {
        for (const productID of input.productIds ?? []) {
          await ragApi.bindProduct(knowledgeBase.ID, productID);
        }
      }
      setCreateOpen(false);
      knowledgeForm.resetFields();
      await loadKnowledgeBases();
      setSelectedID(knowledgeBase.ID);
      message.success("知识库已创建");
    } catch (cause) {
      message.error(cause instanceof Error ? cause.message : "知识库创建失败");
    } finally {
      setSaving(false);
    }
  };

  const createSource = async (input: SourceForm) => {
    if (!selected) return;
    setSaving(true);
    try {
      await ragApi.createTextDocument({
        knowledgeBaseId: selected.ID,
        sourceType: input.sourceType,
        title: input.title.trim(),
        content: input.content.trim(),
      });
      setSourceOpen(false);
      sourceForm.resetFields();
      await loadDetail(selected.ID);
      message.success("知识来源已进入构建队列");
    } catch (cause) {
      message.error(cause instanceof Error ? cause.message : "知识来源创建失败");
    } finally {
      setSaving(false);
    }
  };

  const uploadDocument = async (input: FileForm) => {
    if (!selected || !selectedFile) return;
    setSaving(true);
    try {
      await ragApi.uploadFile(selected.ID, selectedFile, input.title?.trim() || selectedFile.name);
      setFileOpen(false);
      setFileList([]);
      setSelectedFile(undefined);
      fileForm.resetFields();
      await loadDetail(selected.ID);
      message.success("文件已上传并进入构建队列");
    } catch (cause) {
      message.error(cause instanceof Error ? cause.message : "文件上传失败");
    } finally {
      setSaving(false);
    }
  };

  const snapshotProduct = async () => {
    if (!selected || !snapshotProductID) return;
    try {
      await ragApi.createProductSnapshot(selected.ID, snapshotProductID);
      message.success("商品快照已进入构建队列");
      await loadDetail(selected.ID);
    } catch (cause) {
      message.error(cause instanceof Error ? cause.message : "商品快照创建失败");
    }
  };

  const cancelTask = (task: RAGBuildTask) =>
    modal.confirm({
      title: `取消构建任务 #${task.id}？`,
      content: "已写入的 staging 数据不会发布，当前在线索引保持不变。",
      okText: "取消任务",
      okType: "danger",
      cancelText: "返回",
      onOk: async () => {
        await ragApi.cancelTask(task.id);
        message.success("已请求取消任务");
        if (selectedID) await loadDetail(selectedID);
      },
    });

  const retryTask = async (task: RAGBuildTask) => {
    try {
      await ragApi.retryTask(task.id, crypto.randomUUID());
      message.success("已创建重试任务");
      if (selectedID) await loadDetail(selectedID);
    } catch (cause) {
      message.error(cause instanceof Error ? cause.message : "任务重试失败");
    }
  };

  const rollbackIndex = (version: RAGIndexVersion) => {
    if (!selected) return;
    modal.confirm({
      title: "回滚知识库索引？",
      content: `在线检索将切换到 ${version.ID}（${version.chunkCount} 个切片，${version.embeddingModel}）。当前版本会保留为历史版本。`,
      okText: "确认回滚",
      okType: "danger",
      cancelText: "返回",
      onOk: async () => {
        await ragApi.rollbackIndex(selected.ID, version.ID);
        message.success("知识库索引已回滚");
        await Promise.all([loadKnowledgeBases(), loadDetail(selected.ID)]);
      },
    });
  };

  const previewDocument = async (document: RAGDocument) => {
    if (!selected) return;
    setPreviewLoading(true);
    try {
      setChunkPreview(await ragApi.previewChunks(selected.ID, document.ID));
      setPreviewOpen(true);
    } catch (cause) {
      message.error(cause instanceof Error ? cause.message : "切片预览失败");
    } finally {
      setPreviewLoading(false);
    }
  };

  const deleteDocument = (document: RAGDocument) =>
    modal.confirm({
      title: `删除来源“${document.title}”？`,
      content: "该来源会从下一次成功发布的索引中移除，当前在线索引在构建完成前保持不变。",
      okText: "删除并更新索引",
      okType: "danger",
      cancelText: "返回",
      onOk: async () => {
        if (!selected) return;
        await ragApi.deleteDocument(selected.ID, document.ID);
        message.success("已删除来源并排入索引更新");
        await loadDetail(selected.ID);
      },
    });

  const rebuildKnowledgeBase = () => {
    if (!selected) return;
    modal.confirm({
      title: `重建知识库“${selected.name}”？`,
      content: "将按当前来源创建新索引版本；构建成功前继续使用当前在线版本。",
      okText: "开始重建",
      cancelText: "返回",
      onOk: async () => {
        await ragApi.rebuildKnowledgeBase(selected.ID);
        message.success("已创建全量重建任务");
        await loadDetail(selected.ID);
      },
    });
  };

  const documentColumns: TableColumnsType<RAGDocument> = [
    { title: "名称", dataIndex: "title", ellipsis: true },
    {
      title: "来源",
      dataIndex: "sourceType",
      width: 120,
      render: (value: RAGDocument["sourceType"]) => sourceTypeLabel[value],
    },
    {
      title: "版本",
      dataIndex: "currentVersionId",
      width: 90,
      render: (value?: number) => value ?? "-",
    },
    {
      title: "状态",
      dataIndex: "status",
      width: 100,
      render: (value: string) => <Tag>{value === "active" ? "可用" : value}</Tag>,
    },
    { title: "更新时间", dataIndex: "UpdatedAt", width: 170, render: formatDateTime },
    {
      title: "操作",
      width: 150,
      fixed: "right",
      render: (_, document) => (
        <Space size={4}>
          <Button
            type="link"
            loading={previewLoading}
            onClick={() => void previewDocument(document)}
          >
            切片
          </Button>
          <Button type="link" danger onClick={() => deleteDocument(document)}>
            删除
          </Button>
        </Space>
      ),
    },
  ];

  const taskColumns: TableColumnsType<RAGBuildTask> = [
    { title: "任务", dataIndex: "id", width: 84, render: (id: number) => `#${id}` },
    {
      title: "阶段",
      dataIndex: "stage",
      width: 230,
      render: (stage: string, task) =>
        task.status === "running" ? (
          <Space size={8}>
            <span>{stage || "执行中"}</span>
            <Progress percent={task.progress} size="small" style={{ width: 90 }} />
          </Space>
        ) : (
          stage || "-"
        ),
    },
    {
      title: "状态",
      dataIndex: "status",
      width: 100,
      render: (status: RAGBuildTask["status"]) => (
        <Tag color={taskStateColor[status]}>{taskStateLabel[status]}</Tag>
      ),
    },
    { title: "尝试", width: 90, render: (_, task) => `${task.attemptCount}/${task.maxAttempts}` },
    { title: "创建时间", dataIndex: "createdAt", width: 170, render: formatDateTime },
    {
      title: "操作",
      width: 100,
      fixed: "right",
      render: (_, task) => {
        if (task.status === "failed" || task.status === "cancelled") {
          return (
            <Button type="link" onClick={() => void retryTask(task)}>
              重试
            </Button>
          );
        }
        if (task.status === "queued" || task.status === "running") {
          return (
            <Button type="link" danger onClick={() => cancelTask(task)}>
              取消
            </Button>
          );
        }
        return null;
      },
    },
  ];

  return (
    <div className={styles.page}>
      <section className={styles.surface}>
        <div className={styles.sectionToolbar}>
          <Typography.Title level={4} style={{ margin: 0 }}>
            知识库
          </Typography.Title>
          <Button type="primary" onClick={() => setCreateOpen(true)}>
            新建知识库
          </Button>
        </div>
        {error && (
          <Alert
            className={styles.alert}
            type="error"
            showIcon
            message={error}
            action={
              <Button size="small" onClick={() => void loadKnowledgeBases()}>
                重试
              </Button>
            }
          />
        )}
        <div className={styles.split}>
          <aside className={styles.dictionaryList} aria-label="知识库列表">
            {loading ? (
              <Spin />
            ) : knowledgeBases.length === 0 ? (
              <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="暂无知识库" />
            ) : (
              knowledgeBases.map((knowledgeBase) => (
                <button
                  key={knowledgeBase.ID}
                  data-selected={knowledgeBase.ID === selectedID}
                  onClick={() => setSelectedID(knowledgeBase.ID)}
                >
                  <strong>{knowledgeBase.name}</strong>
                  <small>
                    {knowledgeBase.scope === "platform"
                      ? "平台"
                      : knowledgeBase.scope === "product"
                        ? "商品"
                        : "账号"}{" "}
                    · {knowledgeBase.status === "active" ? "可用" : knowledgeBase.status}
                  </small>
                </button>
              ))
            )}
          </aside>
          <div className={styles.dictionaryDetails}>
            {!selected ? (
              <div style={{ padding: 32 }}>
                <Empty description="选择知识库以查看来源和构建任务" />
              </div>
            ) : (
              <>
                <div className={styles.sectionToolbar}>
                  <div>
                    <Typography.Text strong>{selected.name}</Typography.Text>
                    <Typography.Text type="secondary" style={{ marginLeft: 12 }}>
                      {selected.scope === "platform"
                        ? "平台级"
                        : selected.scope === "product"
                          ? "商品级"
                          : "账号级"}{" "}
                      ·{" "}
                      {selected.publishedIndexVersionId
                        ? `已发布 ${selected.publishedIndexVersionId}`
                        : "尚无已发布索引"}
                    </Typography.Text>
                  </div>
                  <Space>
                    {selected.scope === "product" && (
                      <>
                        <Select
                          allowClear
                          value={snapshotProductID}
                          placeholder="选择商品快照"
                          style={{ width: 220 }}
                          onChange={setSnapshotProductID}
                          options={selectedProducts.map((product) => ({
                            value: product.ID,
                            label: product.title,
                          }))}
                        />
                        <Button
                          disabled={!snapshotProductID}
                          onClick={() => void snapshotProduct()}
                        >
                          同步快照
                        </Button>
                      </>
                    )}
                    <Button onClick={() => rebuildKnowledgeBase()}>重建索引</Button>
                    <Button onClick={() => setSourceOpen(true)}>添加 FAQ / 文本</Button>
                    <Button
                      onClick={() => {
                        setFileList([]);
                        setSelectedFile(undefined);
                        setFileOpen(true);
                      }}
                    >
                      上传文档
                    </Button>
                  </Space>
                </div>
                {detailError && (
                  <Alert
                    className={styles.alert}
                    type="error"
                    showIcon
                    message={detailError}
                    action={
                      <Button size="small" onClick={() => void loadDetail(selected.ID)}>
                        重试
                      </Button>
                    }
                  />
                )}
                <Tabs
                  items={[
                    {
                      key: "documents",
                      label: `来源 (${documents.length})`,
                      children: (
                        <Table
                          rowKey="ID"
                          size="small"
                          columns={documentColumns}
                          dataSource={documents}
                          loading={detailLoading}
                          pagination={false}
                          locale={{
                            emptyText: (
                              <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="暂无来源" />
                            ),
                          }}
                        />
                      ),
                    },
                    {
                      key: "tasks",
                      label: `构建任务 (${tasks.length})`,
                      children: (
                        <Table
                          rowKey="id"
                          size="small"
                          columns={taskColumns}
                          dataSource={tasks}
                          loading={detailLoading}
                          pagination={false}
                          scroll={{ x: 800 }}
                          locale={{
                            emptyText: (
                              <Empty
                                image={Empty.PRESENTED_IMAGE_SIMPLE}
                                description="暂无构建任务"
                              />
                            ),
                          }}
                        />
                      ),
                    },
                    {
                      key: "versions",
                      label: `索引版本 (${indexVersions.length})`,
                      children: (
                        <Table
                          rowKey="ID"
                          size="small"
                          dataSource={indexVersions}
                          loading={detailLoading}
                          pagination={false}
                          scroll={{ x: 860 }}
                          columns={[
                            { title: "版本", dataIndex: "ID", ellipsis: true },
                            {
                              title: "状态",
                              dataIndex: "state",
                              width: 110,
                              render: (state: string) => (
                                <Tag
                                  color={
                                    state === "published"
                                      ? "success"
                                      : state === "failed"
                                        ? "error"
                                        : "default"
                                  }
                                >
                                  {state}
                                </Tag>
                              ),
                            },
                            { title: "向量库", dataIndex: "provider", width: 100 },
                            {
                              title: "Embedding",
                              dataIndex: "embeddingModel",
                              width: 180,
                              ellipsis: true,
                            },
                            { title: "切片", dataIndex: "chunkCount", width: 80 },
                            {
                              title: "创建时间",
                              dataIndex: "createdAt",
                              width: 170,
                              render: formatDateTime,
                            },
                            {
                              title: "操作",
                              width: 100,
                              render: (_, version: RAGIndexVersion) =>
                                version.state === "retired" ? (
                                  <Button type="link" danger onClick={() => rollbackIndex(version)}>
                                    回滚
                                  </Button>
                                ) : null,
                            },
                          ]}
                          locale={{
                            emptyText: (
                              <Empty
                                image={Empty.PRESENTED_IMAGE_SIMPLE}
                                description="暂无索引版本"
                              />
                            ),
                          }}
                        />
                      ),
                    },
                    {
                      key: "search",
                      label: "检索实验室",
                      children: (
                        <div style={{ padding: "16px 18px" }}>
                          <Form
                            form={searchForm}
                            layout="inline"
                            initialValues={{ profileId: "hybrid-v1", topK: 8, tokenBudget: 2400 }}
                            onFinish={(input: SearchForm) => void searchKnowledge(input)}
                          >
                            <Form.Item
                              name="accountId"
                              rules={[{ required: true, message: "请选择账号" }]}
                            >
                              <Select
                                placeholder="闲鱼账号"
                                style={{ width: 220 }}
                                options={accounts.map((account) => ({
                                  value: account.ID,
                                  label: account.label,
                                }))}
                              />
                            </Form.Item>
                            <Form.Item name="productId">
                              <Select
                                allowClear
                                placeholder="全部商品"
                                style={{ width: 240 }}
                                options={searchProducts.map((product) => ({
                                  value: product.ID,
                                  label: product.title,
                                }))}
                              />
                            </Form.Item>
                            <Form.Item name="profileId" rules={[{ required: true }]}>
                              <Select
                                style={{ width: 190 }}
                                options={retrievalProfiles.map((profile) => ({
                                  value: profile.ID,
                                  label: profile.ID,
                                }))}
                              />
                            </Form.Item>
                            <Form.Item name="topK" rules={[{ required: true }]}>
                              <InputNumber min={1} max={100} aria-label="Top K" />
                            </Form.Item>
                            <Form.Item name="tokenBudget" rules={[{ required: true }]}>
                              <InputNumber min={1} max={16000} aria-label="上下文 Token 预算" />
                            </Form.Item>
                            <Form.Item name="query" rules={[{ required: true, max: 4000 }]}>
                              <Input.Search
                                placeholder="输入检索问题"
                                style={{ width: 360 }}
                                enterButton="检索"
                                loading={searching}
                                onSearch={() => searchForm.submit()}
                              />
                            </Form.Item>
                            <Form.Item>
                              <Button
                                loading={searching}
                                onClick={() =>
                                  void searchForm.validateFields().then(compareProfiles)
                                }
                              >
                                对比策略
                              </Button>
                            </Form.Item>
                          </Form>
                          {searchError && (
                            <Alert
                              className={styles.alert}
                              type="error"
                              showIcon
                              message={searchError}
                            />
                          )}
                          {searchResult && (
                            <div style={{ marginTop: 20 }}>
                              {searchResult.status === "insufficient_evidence" && (
                                <Alert
                                  type="warning"
                                  showIcon
                                  message="证据不足，当前没有可引用的已发布知识。"
                                />
                              )}
                              {searchResult.answerStatus === "unavailable" && (
                                <Alert
                                  style={{ margin: "12px 0" }}
                                  type="warning"
                                  showIcon
                                  message="回答模型暂不可用，以下仅展示检索证据。"
                                />
                              )}
                              {searchResult.answer && (
                                <section
                                  style={{ padding: "14px 0", borderBottom: "1px solid #e4e7ec" }}
                                >
                                  <Typography.Text strong>基于证据的回答</Typography.Text>
                                  <Typography.Paragraph
                                    style={{ whiteSpace: "pre-wrap", margin: "8px 0" }}
                                  >
                                    {searchResult.answer}
                                  </Typography.Paragraph>
                                  <Typography.Text type="secondary">
                                    {searchResult.answerModel || "回答模型"}
                                  </Typography.Text>
                                </section>
                              )}
                              <Typography.Text type="secondary">
                                Run {searchResult.retrievalRunId} · Profile {searchResult.profileId}
                                @{searchResult.profileVersion} · 索引版本：
                                {searchResult.indexVersionIds.join(", ") || "无"}
                              </Typography.Text>
                              {searchResult.tokenUsage && (
                                <Typography.Paragraph type="secondary" style={{ margin: "6px 0" }}>
                                  回答 Token：输入 {searchResult.tokenUsage.promptTokens} · 输出{" "}
                                  {searchResult.tokenUsage.completionTokens} · 合计{" "}
                                  {searchResult.tokenUsage.totalTokens}
                                </Typography.Paragraph>
                              )}
                              {searchResult.degradations.length > 0 && (
                                <Alert
                                  style={{ marginTop: 12 }}
                                  type="warning"
                                  showIcon
                                  message={`检索降级：${searchResult.degradations.join("、")}`}
                                />
                              )}
                              {searchResult.evidence.map((evidence) => (
                                <section
                                  key={evidence.chunkId}
                                  style={{ padding: "14px 0", borderBottom: "1px solid #e4e7ec" }}
                                >
                                  <Typography.Text strong>
                                    {evidence.title || evidence.sourceUri}
                                  </Typography.Text>
                                  <Typography.Paragraph
                                    style={{ whiteSpace: "pre-wrap", margin: "8px 0" }}
                                  >
                                    {evidence.content}
                                  </Typography.Paragraph>
                                  <Typography.Text type="secondary">
                                    {evidence.source.scope} · 文档 #{evidence.source.documentId} ·
                                    切片 {evidence.source.position} · {evidence.score.toFixed(4)}
                                  </Typography.Text>
                                </section>
                              ))}
                            </div>
                          )}
                          {comparisonResults.length > 0 && (
                            <div
                              style={{
                                display: "grid",
                                gridTemplateColumns: "repeat(auto-fit, minmax(260px, 1fr))",
                                gap: 20,
                                marginTop: 24,
                              }}
                            >
                              {comparisonResults.map((result) => (
                                <section
                                  key={result.profileId}
                                  style={{ borderTop: "2px solid #d9d9d9", paddingTop: 12 }}
                                >
                                  <Typography.Text strong>
                                    {result.profileId}@{result.profileVersion}
                                  </Typography.Text>
                                  <Typography.Paragraph
                                    type="secondary"
                                    style={{ margin: "6px 0" }}
                                  >
                                    Run {result.retrievalRunId}
                                  </Typography.Paragraph>
                                  <Typography.Paragraph
                                    type="secondary"
                                    style={{ margin: "6px 0" }}
                                  >
                                    {Object.entries(result.timingsMs)
                                      .map(([stage, time]) => `${stage} ${time}ms`)
                                      .join(" · ")}
                                  </Typography.Paragraph>
                                  {result.tokenUsage && (
                                    <Typography.Paragraph
                                      type="secondary"
                                      style={{ margin: "6px 0" }}
                                    >
                                      回答 Token {result.tokenUsage.totalTokens}（输入{" "}
                                      {result.tokenUsage.promptTokens} / 输出{" "}
                                      {result.tokenUsage.completionTokens}）
                                    </Typography.Paragraph>
                                  )}
                                  {result.degradations.length > 0 && (
                                    <Tag color="warning">{result.degradations.join(", ")}</Tag>
                                  )}
                                  {result.evidence.map((evidence) => (
                                    <Typography.Paragraph
                                      key={evidence.chunkId}
                                      style={{ fontSize: 12, marginBottom: 8 }}
                                    >
                                      {evidence.title || evidence.sourceUri} ·{" "}
                                      {evidence.score.toFixed(4)}
                                    </Typography.Paragraph>
                                  ))}
                                </section>
                              ))}
                            </div>
                          )}
                        </div>
                      ),
                    },
                  ]}
                />
              </>
            )}
          </div>
        </div>
      </section>

      <Modal
        title="已发布切片"
        open={previewOpen}
        onCancel={() => setPreviewOpen(false)}
        footer={null}
        width={720}
        destroyOnHidden
      >
        {chunkPreview.length === 0 ? (
          <Empty description="当前发布版本没有可预览切片" />
        ) : (
          chunkPreview.map((chunk) => (
            <section
              key={chunk.id}
              style={{ padding: "12px 0", borderBottom: "1px solid #e4e7ec" }}
            >
              <Typography.Text type="secondary">
                切片 {chunk.position} · {chunk.indexVersionId}
              </Typography.Text>
              <Typography.Paragraph style={{ whiteSpace: "pre-wrap", marginBottom: 0 }}>
                {chunk.content}
              </Typography.Paragraph>
            </section>
          ))
        )}
      </Modal>
      <Modal
        title="上传知识文档"
        open={fileOpen}
        confirmLoading={saving}
        onCancel={() => setFileOpen(false)}
        onOk={() => fileForm.submit()}
        okText="上传并构建"
        cancelText="取消"
        destroyOnHidden
      >
        <Form
          form={fileForm}
          layout="vertical"
          onFinish={(input: FileForm) => void uploadDocument(input)}
        >
          <Form.Item name="title" label="标题" rules={[{ max: 500 }]}>
            <Input maxLength={500} placeholder={fileList[0]?.name || "默认使用文件名"} />
          </Form.Item>
          <Form.Item label="文件" required>
            <Upload
              accept=".pdf,.doc,.docx,.xls,.xlsx,.ppt,.pptx,.txt,.md,.html,.csv,.json"
              maxCount={1}
              fileList={fileList}
              beforeUpload={(file) => {
                if (file.size <= 0 || file.size > 25 * 1024 * 1024) {
                  message.error("文件不能为空且不能超过 25 MiB");
                  return Upload.LIST_IGNORE;
                }
                setSelectedFile(file);
                setFileList([{ uid: file.uid, name: file.name, status: "done" }]);
                return false;
              }}
              onRemove={() => {
                setFileList([]);
                setSelectedFile(undefined);
              }}
            >
              <Button>选择文件</Button>
            </Upload>
          </Form.Item>
        </Form>
      </Modal>
      <Modal
        title="新建知识库"
        open={createOpen}
        confirmLoading={saving}
        onCancel={() => setCreateOpen(false)}
        onOk={() => knowledgeForm.submit()}
        okText="创建"
        cancelText="取消"
        destroyOnHidden
      >
        <Form
          form={knowledgeForm}
          layout="vertical"
          onFinish={(input: KnowledgeBaseForm) => void createKnowledgeBase(input)}
          initialValues={{ scope: "account" }}
        >
          <Form.Item name="name" label="名称" rules={[{ required: true, max: 160 }]}>
            <Input maxLength={160} />
          </Form.Item>
          <Form.Item name="scope" label="知识范围" rules={[{ required: true }]}>
            <Select
              options={[
                { value: "account", label: "账号级" },
                { value: "product", label: "商品级" },
                ...(isAdmin ? [{ value: "platform", label: "平台级" }] : []),
              ]}
            />
          </Form.Item>
          {scope !== "platform" && (
            <Form.Item
              name="accountId"
              label="闲鱼账号"
              rules={[{ required: true, message: "请选择账号" }]}
            >
              <Select
                showSearch
                optionFilterProp="label"
                options={accounts.map((account) => ({ value: account.ID, label: account.label }))}
              />
            </Form.Item>
          )}
          {scope === "product" && (
            <Form.Item
              name="productIds"
              label="绑定商品"
              rules={[{ required: true, message: "商品级知识库至少绑定一个商品" }]}
            >
              <Select
                mode="multiple"
                showSearch
                optionFilterProp="label"
                options={products
                  .filter((product) => product.accountId === accountID)
                  .map((product) => ({ value: product.ID, label: product.title }))}
              />
            </Form.Item>
          )}
          <Form.Item name="description" label="说明">
            <Input.TextArea rows={3} maxLength={4000} />
          </Form.Item>
        </Form>
      </Modal>

      <Modal
        title="添加 FAQ / 文本"
        open={sourceOpen}
        confirmLoading={saving}
        onCancel={() => setSourceOpen(false)}
        onOk={() => sourceForm.submit()}
        okText="加入构建"
        cancelText="取消"
        width={640}
        destroyOnHidden
      >
        <Form
          form={sourceForm}
          layout="vertical"
          onFinish={(input: SourceForm) => void createSource(input)}
          initialValues={{ sourceType: "faq" }}
        >
          <Form.Item name="sourceType" label="类型" rules={[{ required: true }]}>
            <Select
              options={[
                { value: "faq", label: "FAQ" },
                { value: "text", label: "文本" },
              ]}
            />
          </Form.Item>
          <Form.Item name="title" label="标题" rules={[{ required: true, max: 500 }]}>
            <Input maxLength={500} />
          </Form.Item>
          <Form.Item name="content" label="内容" rules={[{ required: true, max: 1000000 }]}>
            <Input.TextArea rows={12} showCount maxLength={1000000} />
          </Form.Item>
        </Form>
      </Modal>
    </div>
  );
}
