// Response shapes from query-svc, as pinned in docs/contracts/http.md.

export type Status = "OK" | "ERROR" | "UNSPECIFIED";
export type SpanKind = "SPAN" | "GENERATION" | "RETRIEVAL" | "TOOL" | "CHAIN" | "UNSPECIFIED";
export type AlertMetric = "error_rate" | "cost_usd" | "p95_latency_ms";
export type AlertChannel = "log" | "webhook" | "slack";

export interface Trace {
  traceId: string;
  name: string;
  sessionId: string;
  userId: string;
  tags: string[];
  startTime: string;
  endTime: string;
  durationMs: number;
  status: Status;
  spanCount: number;
  totalTokens: number;
  costUsd: number;
}

export interface Usage {
  promptTokens: number;
  completionTokens: number;
  totalTokens: number;
  costUsd: number;
}

export interface Generation {
  provider: string;
  model: string;
  prompt: string;
  completion: string;
  params: Record<string, unknown>;
  usage: Usage;
}

export interface Span {
  spanId: string;
  parentSpanId: string;
  name: string;
  kind: SpanKind;
  startTime: string;
  endTime: string;
  durationMs: number;
  status: Status;
  errorMessage: string;
  generation: Generation | null;
  metadata: Record<string, unknown>;
}

export interface Eval {
  spanId: string;
  evaluator: string;
  score: number;
  label: string;
  reasoning: string;
  createdAt: string;
}

export interface TraceList {
  traces: Trace[];
  nextCursor: string | null;
}

export interface TraceDetail {
  trace: Trace;
  spans: Span[];
  evals: Eval[];
}

export interface User {
  id: string;
  email: string;
  name: string;
}

export interface LoginResponse {
  token: string;
  expiresAt: string;
  user: User;
}

export interface ProjectSummary {
  id: string;
  name: string;
}

export interface OrgSummary {
  id: string;
  name: string;
  role: "owner" | "member";
  projects: ProjectSummary[];
}

export interface MeResponse {
  user: User;
  orgs: OrgSummary[];
}

export interface SessionItem {
  sessionId: string;
  userId: string;
  traceCount: number;
  errorCount: number;
  firstSeen: string;
  lastSeen: string;
  totalTokens: number;
  costUsd: number;
}

export interface SessionList {
  sessions: SessionItem[];
  nextCursor: string | null;
}

export interface SessionDetail {
  session: SessionItem;
  traces: Trace[];
}

export interface MetricPoint {
  t: string;
  traceCount: number;
  errorCount: number;
  p50LatencyMs: number;
  p95LatencyMs: number;
  totalTokens: number;
  costUsd: number;
}

export interface MetricsResponse {
  bucket: "1m" | "5m" | "1h" | "1d";
  points: MetricPoint[];
  models: string[];
}

export interface EvalFailure {
  traceId: string;
  spanId: string;
  spanName: string;
  evaluator: string;
  score: number;
  label: string;
  reasoning: string;
  createdAt: string;
  traceName: string;
  sessionId: string;
  userId: string;
}

export interface EvalFailuresResponse {
  failures: EvalFailure[];
}

export interface TagBreakdown {
  tag: string;
  value: string;
  traceCount: number;
  errorCount: number;
  costUsd: number;
  p95LatencyMs: number;
}

export interface TagBreakdownResponse {
  tagPrefix: string;
  groups: TagBreakdown[];
}

export interface EvaluatorSummary {
  evaluator: string;
  count: number;
  avgScore: number;
  failCount: number;
}

export interface EvalsSummaryResponse {
  evaluators: EvaluatorSummary[];
}

export interface AlertRule {
  id: string;
  name: string;
  metric: AlertMetric;
  threshold: number;
  windowSeconds: number;
  cooldownSeconds: number;
  channel: AlertChannel;
  target: string;
  enabled: boolean;
  createdAt: string;
  updatedAt: string;
}

export interface AlertRuleList {
  alertRules: AlertRule[];
}

export interface AlertEvent {
  id: string;
  ruleId: string;
  ruleName: string;
  metric: AlertMetric;
  value: number;
  threshold: number;
  message: string;
  firedAt: string;
}

export interface AlertEventList {
  alertEvents: AlertEvent[];
  nextCursor: string | null;
}

export interface APIKeyItem {
  id: string;
  name: string;
  keyPrefix: string;
  createdAt: string;
  revokedAt: string | null;
}

export interface APIKeyList {
  apiKeys: APIKeyItem[];
}

export interface CreatedAPIKey {
  id: string;
  name: string;
  keyPrefix: string;
  key: string;
}

export interface IntegritySummary {
  sdkInstances: number;
  expectedBatches: number;
  storedBatches: number;
  openGaps: number;
  storedTraces: number;
  dlqMessages: number | null;
}

export interface IntegrityInstance {
  sdkInstanceId: string;
  maxSeq: number;
  storedBatches: number;
  missingSeqs: number[];
  storedTraces: number;
  lastSeen: string;
}

export interface ConsumerLag {
  writer: number | null;
  evals: number | null;
  alerter: number | null;
}

export interface IntegrityResponse {
  summary: IntegritySummary;
  instances: IntegrityInstance[];
  consumerLag: ConsumerLag | null;
}
