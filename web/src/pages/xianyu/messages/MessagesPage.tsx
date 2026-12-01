import {
  Alert,
  App,
  Button,
  DatePicker,
  Form,
  Input,
  Modal,
  Pagination,
  Select,
  Space,
  Table,
  Tag,
} from "antd";
import type { GetProps, TableColumnsType } from "antd";
import { useCallback, useEffect, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { accountsApi } from "../../../api/accounts";
import { messagesApi } from "../../../api/messages";
import { productsApi } from "../../../api/products";
import { dictionaryName, useDictionaryOptions } from "../../../hooks/useDictionaryOptions";
import type { XianyuAccount } from "../../../models/account";
import type { CustomerReplySuggestion, XianyuMessage } from "../../../models/message";
import type { Product } from "../../../models/product";
import { formatDateTime } from "../../../utils/format";
import businessStyles from "../../../styles/business.module.css";
import pageStyles from "../../../styles/page.module.css";

type RangeValue = GetProps<typeof DatePicker.RangePicker>["value"];

export function Component() {
  const { options: directions } = useDictionaryOptions("message_direction");
  const { message, modal } = App.useApp();
  const [searchParams] = useSearchParams();
  const initialAccountID = Number(searchParams.get("accountId")) || undefined;
  const initialStart = Number(searchParams.get("startTime")) || undefined;
  const initialEnd = Number(searchParams.get("endTime")) || undefined;
  const [rows, setRows] = useState<XianyuMessage[]>([]);
  const [accounts, setAccounts] = useState<XianyuAccount[]>([]);
  const [products, setProducts] = useState<Product[]>([]);
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(10);
  const [total, setTotal] = useState(0);
  const [accountId, setAccountId] = useState<number | undefined>(initialAccountID);
  const [productId, setProductId] = useState<number>();
  const [direction, setDirection] = useState<string>();
  const [externalProductId, setExternalProductId] = useState("");
  const [buyerName, setBuyerName] = useState("");
  const [content, setContent] = useState("");
  const [timeRange, setTimeRange] = useState<RangeValue>();
  const [applied, setApplied] = useState({
    externalProductId: "",
    buyerName: "",
    content: "",
    startTime: initialStart,
    endTime: initialEnd,
  });
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [replyTarget, setReplyTarget] = useState<XianyuMessage | null>(null);
  const [replySuggestion, setReplySuggestion] = useState<CustomerReplySuggestion | null>(null);
  const [suggestingMessageId, setSuggestingMessageId] = useState<number>();
  const [sending, setSending] = useState(false);
  const [replyForm] = Form.useForm<{ text: string }>();

  const load = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const response = await messagesApi.list({
        page,
        pageSize,
        accountId,
        productId,
        direction,
        ...applied,
      });
      setRows(response.list);
      setTotal(response.total);
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : "消息加载失败");
    } finally {
      setLoading(false);
    }
  }, [page, pageSize, accountId, productId, direction, applied]);

  useEffect(() => {
    void load();
  }, [load]);
  useEffect(() => {
    void accountsApi
      .list({ page: 1, pageSize: 100 })
      .then((response) => setAccounts(response.list))
      .catch((cause) => setError(cause instanceof Error ? cause.message : "账号加载失败"));
  }, []);
  useEffect(() => {
    void productsApi
      .listAll()
      .then(setProducts)
      .catch(() => undefined);
  }, []);

  const applyFilters = () => {
    setApplied({
      externalProductId: externalProductId.trim(),
      buyerName: buyerName.trim(),
      content: content.trim(),
      startTime: timeRange?.[0]?.valueOf(),
      endTime: timeRange?.[1]?.valueOf(),
    });
    setPage(1);
  };

  const reset = () => {
    setAccountId(undefined);
    setProductId(undefined);
    setDirection(undefined);
    setExternalProductId("");
    setBuyerName("");
    setContent("");
    setTimeRange(undefined);
    setApplied({
      externalProductId: "",
      buyerName: "",
      content: "",
      startTime: undefined,
      endTime: undefined,
    });
    setPage(1);
  };

  const sendReply = async ({ text }: { text: string }) => {
    if (!replyTarget) return;
    setSending(true);
    try {
      await messagesApi.reply(replyTarget.ID, text.trim());
      message.success("消息已发送，会话已转为人工接管");
      setReplyTarget(null);
      setReplySuggestion(null);
      replyForm.resetFields();
      await load();
    } finally {
      setSending(false);
    }
  };

  const suggestReply = async (record: XianyuMessage) => {
    setSuggestingMessageId(record.ID);
    try {
      let suggestion = await messagesApi.suggestReply(record.ID);
      if (suggestion.answerStatus === "processing") {
        const deadline = Date.now() + 15_000;
        while (Date.now() < deadline && suggestion.answerStatus === "processing") {
          await new Promise((resolve) => window.setTimeout(resolve, 500));
          const task = await messagesApi.customerReplyTask(record.ID);
          if (task.status === "ready" || task.status === "needs_human") {
            suggestion = task.result ?? {
              answerStatus: "insufficient_evidence",
              evidence: [],
              degradations: [],
            };
          } else if (task.status === "cancelled") {
            suggestion = { answerStatus: "cancelled", evidence: [], degradations: [] };
          } else if (task.status === "failed") {
            suggestion = { answerStatus: "unavailable", evidence: [], degradations: [] };
          }
        }
      }
      if (suggestion.answerStatus === "processing") {
        message.info("客服建议仍在生成，可稍后重新查看");
        return;
      }
      if (suggestion.answerStatus === "requires_live_data") {
        message.warning("该问题需要读取实时商品或订单信息，请核对业务数据后人工回复");
        return;
      }
      if (suggestion.answerStatus === "cancelled") {
        message.info("该会话已有更新消息或已被人工接管，旧建议已取消");
        return;
      }
      if (
        suggestion.answerStatus !== "generated" ||
        !suggestion.answer ||
        suggestion.evidence.length === 0
      ) {
        message.warning("没有足够的知识证据生成建议，请人工回复或转交处理");
        return;
      }
      setReplyTarget(record);
      setReplySuggestion(suggestion);
      replyForm.setFieldsValue({ text: suggestion.answer });
    } catch (cause) {
      message.error(cause instanceof Error ? cause.message : "客服建议生成失败");
    } finally {
      setSuggestingMessageId(undefined);
    }
  };

  const toggleTakeover = (record: XianyuMessage) => {
    const active = !record.takeoverActive;
    modal.confirm({
      title: active ? "确认人工接管？" : "确认释放接管？",
      content: active ? "接管后该会话将暂停自动回复。" : "释放后该会话可以再次触发自动回复。",
      okText: active ? "接管" : "释放",
      cancelText: "取消",
      onOk: async () => {
        await messagesApi.updateTakeover(record.ID, active);
        message.success(active ? "已人工接管" : "已释放接管");
        await load();
      },
    });
  };

  const renderActions = (record: XianyuMessage) => (
    <Space size={2}>
      <Button
        type="link"
        className={pageStyles.linkButton}
        loading={suggestingMessageId === record.ID}
        disabled={record.direction !== "inbound" || record.contentType === 25}
        onClick={() => void suggestReply(record)}
      >
        生成建议
      </Button>
      <Button
        type="link"
        className={pageStyles.linkButton}
        disabled={record.direction !== "inbound" || record.contentType === 25}
        onClick={() => {
          setReplySuggestion(null);
          setReplyTarget(record);
          replyForm.setFieldsValue({ text: "" });
        }}
      >
        回复
      </Button>
      <Button type="link" className={pageStyles.linkButton} onClick={() => toggleTakeover(record)}>
        {record.takeoverActive ? "释放" : "接管"}
      </Button>
    </Space>
  );

  const columns: TableColumnsType<XianyuMessage> = [
    {
      title: "序号",
      width: 64,
      align: "center",
      render: (_value, _record, index) => (page - 1) * pageSize + index + 1,
    },
    {
      title: "时间",
      dataIndex: "messageTime",
      width: 130,
      render: (value: number, record) => formatDateTime(value || record.CreatedAt),
    },
    { title: "账号", dataIndex: "accountLabel", width: 95, ellipsis: true },
    {
      title: "发送方",
      dataIndex: "senderUserName",
      width: 105,
      ellipsis: true,
      render: (value: string, record) => value || record.senderUserId || "-",
    },
    {
      title: "方向",
      dataIndex: "direction",
      width: 75,
      render: (value: string) => (
        <Tag color={value === "inbound" ? "processing" : "default"}>
          {dictionaryName(directions, value)}
        </Tag>
      ),
    },
    {
      title: "消息内容",
      dataIndex: "content",
      width: 280,
      render: (value: string, record) => (
        <div className={businessStyles.messageContent}>
          {record.contentType === 25 ? "平台消息" : value || "-"}
        </div>
      ),
    },
    {
      title: "商品编码",
      dataIndex: "externalProductId",
      width: 110,
      ellipsis: true,
      render: (value: string) => value || "-",
    },
    {
      title: "订单号",
      dataIndex: "externalOrderId",
      width: 120,
      ellipsis: true,
      render: (value: string) => value || "-",
    },
    {
      title: "接管状态",
      dataIndex: "takeoverActive",
      width: 85,
      render: (value: boolean) => (
        <Tag color={value ? "warning" : "default"}>{value ? "人工接管" : "自动处理"}</Tag>
      ),
    },
    {
      title: "操作",
      key: "actions",
      width: 110,
      fixed: "right",
      render: (_, record) => renderActions(record),
    },
  ];

  return (
    <div className={pageStyles.page}>
      <section className={pageStyles.surface}>
        <div className={pageStyles.filters} style={{ flexWrap: "wrap" }}>
          <Select
            allowClear
            value={accountId}
            placeholder="全部账号"
            style={{ width: 160 }}
            options={accounts.map((account) => ({ value: account.ID, label: account.label }))}
            onChange={(value) => {
              setAccountId(value);
              setPage(1);
            }}
          />
          <Select
            allowClear
            showSearch
            optionFilterProp="label"
            value={productId}
            placeholder="全部商品"
            style={{ width: 200 }}
            options={products.map((product) => ({ value: product.ID, label: product.title }))}
            onChange={(value) => {
              setProductId(value);
              setPage(1);
            }}
          />
          <DatePicker.RangePicker showTime value={timeRange} onChange={setTimeRange} />
          <Select
            allowClear
            value={direction}
            placeholder="全部方向"
            style={{ width: 130 }}
            options={directions.map(({ code, name }) => ({ value: code, label: name }))}
            onChange={(value) => {
              setDirection(value);
              setPage(1);
            }}
          />
          <Input
            value={externalProductId}
            allowClear
            placeholder="商品编码"
            style={{ width: 160 }}
            onChange={(event) => setExternalProductId(event.target.value)}
          />
          <Input
            value={buyerName}
            allowClear
            placeholder="买家名称"
            style={{ width: 140 }}
            onChange={(event) => setBuyerName(event.target.value)}
          />
          <Input
            value={content}
            allowClear
            placeholder="消息内容"
            style={{ width: 180 }}
            onChange={(event) => setContent(event.target.value)}
          />
          <Space>
            <Button type="primary" onClick={applyFilters}>
              查询
            </Button>
            <Button onClick={reset}>重置</Button>
          </Space>
        </div>
        {error && (
          <Alert
            className={pageStyles.alert}
            type="error"
            showIcon
            title={error}
            closable
            onClose={() => setError("")}
          />
        )}
        <div className={pageStyles.table}>
          <Table<XianyuMessage>
            rowKey="ID"
            size="small"
            loading={loading}
            columns={columns}
            dataSource={rows}
            pagination={false}
            scroll={{ x: 1110 }}
          />
        </div>
        <div className={pageStyles.pagination}>
          <Pagination
            current={page}
            pageSize={pageSize}
            total={total}
            showSizeChanger
            pageSizeOptions={[10, 20, 50]}
            onChange={(nextPage, nextSize) => {
              setPage(nextSize === pageSize ? nextPage : 1);
              setPageSize(nextSize);
            }}
          />
        </div>
      </section>
      <Modal
        open={Boolean(replyTarget)}
        title="人工回复"
        okText="发送"
        cancelText="取消"
        confirmLoading={sending}
        destroyOnHidden
        onCancel={() => {
          setReplyTarget(null);
          setReplySuggestion(null);
        }}
        onOk={() => replyForm.submit()}
      >
        {replySuggestion && (
          <>
            <Alert
              type="info"
              showIcon
              title="以下为人工审核建议，不会自动发送"
              style={{ marginBottom: 12 }}
            />
            <div
              aria-label="回复建议引用"
              style={{
                maxHeight: 180,
                overflowY: "auto",
                marginBottom: 16,
                borderTop: "1px solid #dce1e8",
              }}
            >
              {replySuggestion.evidence.map((evidence) => (
                <div
                  key={evidence.chunkId}
                  style={{ padding: "10px 0", borderBottom: "1px solid #dce1e8" }}
                >
                  <div style={{ display: "flex", justifyContent: "space-between", gap: 12 }}>
                    <strong>{evidence.title || "知识证据"}</strong>
                    <Tag>{evidence.source.scope}</Tag>
                  </div>
                  <div style={{ marginTop: 6, whiteSpace: "pre-wrap", overflowWrap: "anywhere" }}>
                    {evidence.content}
                  </div>
                </div>
              ))}
            </div>
          </>
        )}
        <Alert
          type="warning"
          showIcon
          title="发送成功后，该会话将进入人工接管，自动回复暂停。"
          style={{ marginBottom: 16 }}
        />
        <Form form={replyForm} layout="vertical" onFinish={sendReply}>
          <Form.Item
            name="text"
            label="回复内容"
            rules={[
              { required: true, whitespace: true, message: "请输入回复内容" },
              { max: 4000, message: "最多 4000 个字符" },
            ]}
          >
            <Input.TextArea rows={5} maxLength={4000} showCount />
          </Form.Item>
        </Form>
      </Modal>
    </div>
  );
}
