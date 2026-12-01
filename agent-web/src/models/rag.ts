export type RAGKnowledgeBase = {
  ID: number;
  CreatedAt: string;
  UpdatedAt: string;
  accountId?: number;
  publishedIndexVersionId?: string;
  scope: "account" | "product" | "platform";
  name: string;
  description: string;
  status: string;
};

export type RAGDocument = {
  ID: number;
  CreatedAt: string;
  UpdatedAt: string;
  knowledgeBaseId: number;
  sourceType: "faq" | "text" | "product_snapshot" | "file";
  title: string;
  sourceUri: string;
  currentVersionId?: number;
  status: string;
};

export type RAGBuildTask = {
  id: number;
  documentVersionId: number;
  retryOfTaskId?: number;
  indexVersionId: string;
  pipelineVersion: string;
  status: "queued" | "running" | "succeeded" | "failed" | "cancelled";
  stage: string;
  progress: number;
  attemptCount: number;
  maxAttempts: number;
  cancelRequested: boolean;
  lastErrorCode?: string;
  completedAt?: string;
  createdAt: string;
  updatedAt: string;
};

export type RAGTextBuild = {
  document: RAGDocument;
  documentVersion: { id: number; contentSha256: string; status: string };
  indexVersion: { id: string; state: string };
  task: RAGBuildTask;
};

export type RAGSearchResult = {
  retrievalRunId: string;
  status: "ok" | "insufficient_evidence";
  answerStatus: "generated" | "unavailable" | "insufficient_evidence";
  answer?: string;
  answerModel?: string;
  evidence: {
    chunkId: string;
    content: string;
    title: string;
    sourceUri: string;
    score: number;
    source: {
      scope: "platform" | "account" | "product";
      knowledgeBaseId: number;
      documentId: number;
      documentVersionId: number;
      indexVersionId: string;
      position: number;
    };
  }[];
  indexVersionIds: string[];
  profileId: string;
  profileVersion: string;
  rewrittenQueries: string[];
  degradations: string[];
  embeddingModel?: string;
  rerankerModel?: string;
  tokenUsage?: {
    promptTokens: number;
    completionTokens: number;
    totalTokens: number;
  };
  timingsMs: Record<string, number>;
};

export type RAGRetrievalProfile = {
  ID: string;
  Version: string;
  RRFConstant: number;
  RewriteQueries: boolean;
  ExpandParents: boolean;
  Rerank: boolean;
};

export type RAGChunkPreview = {
  id: string;
  position: number;
  content: string;
  sourceUri: string;
  indexVersionId: string;
};

export type RAGIndexVersion = {
  ID: string;
  knowledgeBaseId: number;
  provider: string;
  embeddingModel: string;
  dimensions: number;
  state: "staging" | "published" | "retired" | "failed" | "deleting";
  chunkCount: number;
  createdAt: string;
  publishedAt?: string;
  retiredAt?: string;
};
