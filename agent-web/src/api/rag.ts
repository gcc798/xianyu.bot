import type {
  RAGBuildTask,
  RAGChunkPreview,
  RAGDocument,
  RAGKnowledgeBase,
  RAGIndexVersion,
  RAGRetrievalProfile,
  RAGSearchResult,
  RAGTextBuild,
} from "../models/rag";
import { queryString, request } from "./client";

export const ragApi = {
  profiles: () => request<RAGRetrievalProfile[]>("/xy/rag/profiles"),
  knowledgeBases: () => request<RAGKnowledgeBase[]>("/xy/rag/knowledge-bases"),
  createKnowledgeBase: (input: {
    scope: "account" | "product" | "platform";
    accountId?: number;
    name: string;
    description: string;
  }) =>
    request<RAGKnowledgeBase>("/xy/rag/knowledge-bases", {
      method: "POST",
      body: JSON.stringify(input),
    }),
  documents: (knowledgeBaseId: number) =>
    request<RAGDocument[]>(`/xy/rag/documents${queryString({ knowledgeBaseId })}`),
  createTextDocument: (input: {
    knowledgeBaseId: number;
    sourceType: "faq" | "text";
    title: string;
    content: string;
  }) =>
    request<RAGTextBuild>("/xy/rag/documents/text", {
      method: "POST",
      body: JSON.stringify(input),
    }),
  uploadFile: (knowledgeBaseId: number, file: File, title: string) => {
    const form = new FormData();
    form.set("knowledgeBaseId", String(knowledgeBaseId));
    form.set("title", title);
    form.set("file", file);
    return request<RAGTextBuild>("/xy/rag/documents/file", { method: "POST", body: form });
  },
  bindProduct: (knowledgeBaseId: number, productId: number) =>
    request<Record<string, never>>("/xy/rag/knowledge-bases/products", {
      method: "PUT",
      body: JSON.stringify({ knowledgeBaseId, productId }),
    }),
  unbindProduct: (knowledgeBaseId: number, productId: number) =>
    request<Record<string, never>>("/xy/rag/knowledge-bases/products", {
      method: "DELETE",
      body: JSON.stringify({ knowledgeBaseId, productId }),
    }),
  createProductSnapshot: (knowledgeBaseId: number, productId: number) =>
    request<RAGTextBuild>("/xy/rag/documents/product-snapshot", {
      method: "POST",
      body: JSON.stringify({ knowledgeBaseId, productId }),
    }),
  tasks: (knowledgeBaseId: number) =>
    request<RAGBuildTask[]>(`/xy/rag/tasks${queryString({ knowledgeBaseId })}`),
  indexVersions: (knowledgeBaseId: number) =>
    request<RAGIndexVersion[]>(
      `/xy/rag/knowledge-bases/index-versions${queryString({ knowledgeBaseId })}`,
    ),
  rollbackIndex: (knowledgeBaseId: number, indexVersionId: string) =>
    request<Record<string, never>>("/xy/rag/knowledge-bases/rollback", {
      method: "POST",
      body: JSON.stringify({ knowledgeBaseId, indexVersionId }),
    }),
  cancelTask: (id: number) =>
    request<Record<string, never>>("/xy/rag/tasks/cancel", {
      method: "POST",
      body: JSON.stringify({ id }),
    }),
  retryTask: (id: number, idempotencyKey: string) =>
    request<RAGBuildTask>("/xy/rag/tasks/retry", {
      method: "POST",
      body: JSON.stringify({ id, idempotencyKey }),
    }),
  search: (input: {
    accountId: number;
    productId?: number;
    query: string;
    topK: number;
    tokenBudget: number;
    profileId: string;
  }) =>
    request<RAGSearchResult>("/xy/rag/query", {
      method: "POST",
      body: JSON.stringify(input),
    }),
  previewChunks: (knowledgeBaseId: number, documentId: number) =>
    request<RAGChunkPreview[]>(`/xy/rag/chunks${queryString({ knowledgeBaseId, documentId })}`),
  deleteDocument: (knowledgeBaseId: number, documentId: number) =>
    request<RAGTextBuild>("/xy/rag/documents/delete", {
      method: "POST",
      body: JSON.stringify({ knowledgeBaseId, documentId }),
    }),
  rebuildKnowledgeBase: (knowledgeBaseId: number) =>
    request<{ indexVersion: { id: string }; task: RAGBuildTask }>(
      "/xy/rag/knowledge-bases/rebuild",
      {
        method: "POST",
        body: JSON.stringify({ knowledgeBaseId }),
      },
    ),
};
