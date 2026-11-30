export type XianyuMessage = {
  ID: number;
  CreatedAt: string;
  accountId: number;
  accountLabel: string;
  pnmId: string;
  sessionId: string;
  contentType: number;
  content: string;
  senderUserName: string;
  senderUserId: string;
  externalProductId: string;
  externalOrderId: string;
  messageTime: number;
  direction: string;
  source: string;
  takeoverActive: boolean;
};

export type CustomerReplySuggestion = {
  answerStatus: string;
  answer?: string;
  evidence: {
    chunkId: string;
    content: string;
    title: string;
    score: number;
    source: { scope: string };
  }[];
  degradations: string[];
};

export type CustomerReplyTask = {
  id: number;
  messageId: number;
  sessionId: string;
  status: "pending" | "running" | "ready" | "needs_human" | "failed" | "cancelled";
  result?: CustomerReplySuggestion;
  errorCode?: string;
};

export type MessageSearch = {
  page: number;
  pageSize: number;
  accountId?: number;
  productId?: number;
  sessionId?: string;
  direction?: string;
  externalProductId?: string;
  buyerName?: string;
  content?: string;
  startTime?: number;
  endTime?: number;
};
