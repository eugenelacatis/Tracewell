// Server-only client for query-svc (via the Envoy gateway on WEB_QUERY_URL).
// Session tokens sit in an httpOnly cookie and never reach client JavaScript.
import "server-only";

import { cache } from "react";
import { cookies } from "next/headers";
import { redirect } from "next/navigation";
import { PROJECT_COOKIE, SESSION_COOKIE } from "./cookies";
import { signInPath } from "./demo";
import type {
  AlertChannel,
  AlertEventList,
  AlertMetric,
  AlertRule,
  AlertRuleList,
  APIKeyList,
  CreatedAPIKey,
  EvalFailuresResponse,
  EvalsSummaryResponse,
  IntegrityResponse,
  LoginResponse,
  MeResponse,
  MetricsResponse,
  ProjectSummary,
  SessionDetail,
  SessionList,
  TagBreakdownResponse,
  TraceDetail,
  TraceList,
} from "./types";

export class QueryError extends Error {
  constructor(
    public status: number,
    public code: string,
    message: string,
  ) {
    super(message);
  }
}

export interface AuthContext {
  token: string;
  me: MeResponse;
  activeProject: ProjectSummary | null;
  allProjects: Array<ProjectSummary & { orgId: string; orgName: string; role: "owner" | "member" }>;
}

function queryBaseUrl(): string {
  return (process.env.WEB_QUERY_URL ?? "http://localhost:8080").replace(/\/+$/, "");
}

async function rawRequest<T>(
  path: string,
  init: RequestInit & { token?: string; projectId?: string } = {},
): Promise<T> {
  const base = queryBaseUrl();
  const headers = new Headers(init.headers);
  if (init.token) {
    headers.set("Authorization", `Bearer ${init.token}`);
  }
  if (init.projectId) {
    headers.set("X-Tracewell-Project", init.projectId);
  }
  if (init.body && !headers.has("Content-Type")) {
    headers.set("Content-Type", "application/json");
  }

  let res: Response;
  try {
    res = await fetch(`${base}${path}`, {
      ...init,
      headers,
      cache: "no-store",
    });
  } catch {
    throw new QueryError(0, "unreachable", `Gateway / query-svc is not reachable at ${base}`);
  }

  if (res.status === 204) {
    return undefined as T;
  }

  if (!res.ok) {
    const body = (await res.json().catch(() => null)) as {
      error?: { code: string; message: string };
    } | null;
    throw new QueryError(
      res.status,
      body?.error?.code ?? "unknown",
      body?.error?.message ?? `query-svc returned ${res.status}`,
    );
  }

  return (await res.json()) as T;
}

export async function loginWithPassword(email: string, password: string): Promise<LoginResponse> {
  return rawRequest<LoginResponse>("/v1/auth/login", {
    method: "POST",
    body: JSON.stringify({ email, password }),
  });
}

export async function logoutSession(token: string): Promise<void> {
  await rawRequest<void>("/v1/auth/logout", {
    method: "POST",
    token,
  });
}

export async function fetchMeWithToken(token: string): Promise<MeResponse> {
  return rawRequest<MeResponse>("/v1/me", { token });
}

// resolveOptionalAuth checks if the current request carries a valid session without redirecting.
export const resolveOptionalAuth = cache(async (): Promise<AuthContext | null> => {
  const store = await cookies();
  const token = store.get(SESSION_COOKIE)?.value;
  if (!token) return null;

  let me: MeResponse;
  try {
    me = await fetchMeWithToken(token);
  } catch (err) {
    if (err instanceof QueryError && err.status === 401) {
      return null;
    }
    throw err;
  }

  const allProjects = me.orgs.flatMap((org) =>
    org.projects.map((p) => ({
      id: p.id,
      name: p.name,
      orgId: org.id,
      orgName: org.name,
      role: org.role,
    })),
  );
  const cookieProjectId = store.get(PROJECT_COOKIE)?.value;
  const matched = allProjects.find((p) => p.id === cookieProjectId) ?? allProjects[0] ?? null;

  return {
    token,
    me,
    activeProject: matched ? { id: matched.id, name: matched.name } : null,
    allProjects,
  };
});

// requireAuth redirects unauthenticated requests to /login, or to /demo in public demo mode.
export async function requireAuth(): Promise<AuthContext> {
  const ctx = await resolveOptionalAuth();
  if (!ctx) {
    redirect(signInPath());
  }
  return ctx;
}

async function projectRequest<T>(path: string, init: RequestInit = {}): Promise<T> {
  const ctx = await requireAuth();
  if (!ctx.activeProject) {
    throw new QueryError(400, "no_project", "Your organization does not have a project yet.");
  }
  try {
    return await rawRequest<T>(path, {
      ...init,
      token: ctx.token,
      projectId: ctx.activeProject.id,
    });
  } catch (err) {
    if (err instanceof QueryError && err.status === 401) {
      redirect(signInPath());
    }
    throw err;
  }
}

export function listTraces(params: {
  cursor?: string;
  limit?: number;
  from?: string;
  to?: string;
}): Promise<TraceList> {
  const q = new URLSearchParams();
  if (params.cursor) q.set("cursor", params.cursor);
  if (params.limit) q.set("limit", String(params.limit));
  if (params.from) q.set("from", params.from);
  if (params.to) q.set("to", params.to);
  const qs = q.toString();
  return projectRequest<TraceList>(`/v1/traces${qs ? `?${qs}` : ""}`);
}

export function getTrace(traceId: string): Promise<TraceDetail> {
  return projectRequest<TraceDetail>(`/v1/traces/${encodeURIComponent(traceId)}`);
}

export function listSessions(params: {
  cursor?: string;
  limit?: number;
  from?: string;
  to?: string;
}): Promise<SessionList> {
  const q = new URLSearchParams();
  if (params.cursor) q.set("cursor", params.cursor);
  if (params.limit) q.set("limit", String(params.limit));
  if (params.from) q.set("from", params.from);
  if (params.to) q.set("to", params.to);
  const qs = q.toString();
  return projectRequest<SessionList>(`/v1/sessions${qs ? `?${qs}` : ""}`);
}

export function getSession(sessionId: string): Promise<SessionDetail> {
  return projectRequest<SessionDetail>(`/v1/sessions/${encodeURIComponent(sessionId)}`);
}

export function getMetrics(params: {
  from: string;
  to: string;
  bucket: "1m" | "5m" | "1h" | "1d";
  model?: string;
}): Promise<MetricsResponse> {
  const q = new URLSearchParams({
    from: params.from,
    to: params.to,
    bucket: params.bucket,
  });
  if (params.model) q.set("model", params.model);
  return projectRequest<MetricsResponse>(`/v1/metrics?${q.toString()}`);
}

export function getEvalsSummary(params: {
  from?: string;
  to?: string;
}): Promise<EvalsSummaryResponse> {
  const q = new URLSearchParams();
  if (params.from) q.set("from", params.from);
  if (params.to) q.set("to", params.to);
  const qs = q.toString();
  return projectRequest<EvalsSummaryResponse>(`/v1/evals/summary${qs ? `?${qs}` : ""}`);
}

/** The newest failed evals (score < 0.5) in the window, newest first. */
export function getEvalFailures(params: {
  from?: string;
  to?: string;
  limit?: number;
}): Promise<EvalFailuresResponse> {
  const q = new URLSearchParams();
  if (params.from) q.set("from", params.from);
  if (params.to) q.set("to", params.to);
  if (params.limit) q.set("limit", String(params.limit));
  const qs = q.toString();
  return projectRequest<EvalFailuresResponse>(`/v1/evals/failures${qs ? `?${qs}` : ""}`);
}

/** Traces grouped by each tag that starts with tagPrefix, highest spend first. */
export function getTagBreakdown(params: {
  tagPrefix: string;
  from?: string;
  to?: string;
}): Promise<TagBreakdownResponse> {
  const q = new URLSearchParams({ tag_prefix: params.tagPrefix });
  if (params.from) q.set("from", params.from);
  if (params.to) q.set("to", params.to);
  return projectRequest<TagBreakdownResponse>(`/v1/metrics/breakdown?${q.toString()}`);
}

export function getIntegrity(): Promise<IntegrityResponse> {
  return projectRequest<IntegrityResponse>("/v1/integrity");
}

export function listAlertRules(): Promise<AlertRuleList> {
  return projectRequest<AlertRuleList>("/v1/alert-rules");
}

export function createAlertRule(input: {
  name: string;
  metric: AlertMetric;
  threshold: number;
  windowSeconds: number;
  cooldownSeconds: number;
  channel: AlertChannel;
  target: string;
  enabled: boolean;
}): Promise<AlertRule> {
  return projectRequest<AlertRule>("/v1/alert-rules", {
    method: "POST",
    body: JSON.stringify(input),
  });
}

export function patchAlertRule(
  id: string,
  patch: Partial<{
    name: string;
    metric: AlertMetric;
    threshold: number;
    windowSeconds: number;
    cooldownSeconds: number;
    channel: AlertChannel;
    target: string;
    enabled: boolean;
  }>,
): Promise<AlertRule> {
  return projectRequest<AlertRule>(`/v1/alert-rules/${encodeURIComponent(id)}`, {
    method: "PATCH",
    body: JSON.stringify(patch),
  });
}

export function deleteAlertRule(id: string): Promise<void> {
  return projectRequest<void>(`/v1/alert-rules/${encodeURIComponent(id)}`, {
    method: "DELETE",
  });
}

export function listAlertEvents(params: {
  cursor?: string;
  limit?: number;
  ruleId?: string;
}): Promise<AlertEventList> {
  const q = new URLSearchParams();
  if (params.cursor) q.set("cursor", params.cursor);
  if (params.limit) q.set("limit", String(params.limit));
  if (params.ruleId) q.set("ruleId", params.ruleId);
  const qs = q.toString();
  return projectRequest<AlertEventList>(`/v1/alert-events${qs ? `?${qs}` : ""}`);
}

export async function listAPIKeys(projectId: string): Promise<APIKeyList> {
  const ctx = await requireAuth();
  return rawRequest<APIKeyList>(`/v1/projects/${encodeURIComponent(projectId)}/api-keys`, {
    token: ctx.token,
  });
}

export async function createAPIKey(projectId: string, name: string): Promise<CreatedAPIKey> {
  const ctx = await requireAuth();
  return rawRequest<CreatedAPIKey>(`/v1/projects/${encodeURIComponent(projectId)}/api-keys`, {
    method: "POST",
    token: ctx.token,
    body: JSON.stringify({ name }),
  });
}

export async function revokeAPIKey(projectId: string, id: string): Promise<void> {
  const ctx = await requireAuth();
  await rawRequest<void>(
    `/v1/projects/${encodeURIComponent(projectId)}/api-keys/${encodeURIComponent(id)}`,
    {
      method: "DELETE",
      token: ctx.token,
    },
  );
}

export async function createProject(
  orgId: string,
  name: string,
): Promise<{ id: string; orgId: string; name: string }> {
  const ctx = await requireAuth();
  return rawRequest<{ id: string; orgId: string; name: string }>("/v1/projects", {
    method: "POST",
    token: ctx.token,
    body: JSON.stringify({ orgId, name }),
  });
}
