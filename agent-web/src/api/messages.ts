import type { EmptyResponse, PageResult } from "../models/http";
import type { CustomerReplySuggestion, MessageSearch, XianyuMessage } from "../models/message";
import { queryString, request } from "./client";

export const messagesApi = {
  list: (input: MessageSearch) =>
    request<PageResult<XianyuMessage>>(`/xy/message/list${queryString(input)}`),
  reply: (messageId: number, text: string) =>
    request<EmptyResponse>("/xy/message/reply", {
      method: "POST",
      body: JSON.stringify({ messageId, text }),
    }),
  suggestReply: (messageId: number) =>
    request<CustomerReplySuggestion>(`/xy/message/${messageId}/suggestion`, { method: "POST" }),
  updateTakeover: (messageId: number, active: boolean) =>
    request<EmptyResponse>("/xy/message/takeover", {
      method: "PUT",
      body: JSON.stringify({ messageId, active }),
    }),
};
