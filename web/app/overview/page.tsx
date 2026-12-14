import type { ReactNode } from "react";
import Link from "next/link";
import { unstable_rethrow } from "next/navigation";
import {
  CostChart,
  ErrorRateChart,
  LatencyChart,
  TraceVolumeChart,
} from "@/components/charts";
import { AppShell } from "@/components/shell";
import { ErrorState, ScoreBadge } from "@/components/states";
import { isDemoGuest } from "@/lib/demo";
import { formatCost, formatDuration, formatNumber, formatTime } from "@/lib/format";
import {
  getEvalFailures,
  getEvalsSummary,
  getMetrics,
  getTagBreakdown,
  requireAuth,
} from "@/lib/query";
import type { EvalFailure, EvaluatorSummary, MetricsResponse, TagBreakdown } from "@/lib/types";

// Traces tagged "customer:<name>" are grouped into the spend-by-customer table.
const CUSTOMER_TAG_PREFIX = "customer:";

// "phone,credit_card" reads as "phone, credit card".
function readableLabel(label: string): string {
  return label.split(",").map((part) => part.replaceAll("_", " ")).join(", ");
}

type RangeKey = "15m" | "1h" | "6h" | "24h" | "7d" | "30d";

const RANGES: Record<RangeKey, { label: string; ms: number; bucket: "1m" | "5m" | "1h" | "1d" }> = {
  "15m": { label: "15m", ms: 15 * 60_000, bucket: "1m" },
  "1h": { label: "1h", ms: 60 * 60_000, bucket: "1m" },
  "6h": { label: "6h", ms: 6 * 60 * 60_000, bucket: "5m" },
  "24h": { label: "24h", ms: 24 * 60 * 60_000, bucket: "1h" },
  "7d": { label: "7d", ms: 7 * 24 * 60 * 60_000, bucket: "1h" },
  "30d": { label: "30d", ms: 30 * 24 * 60 * 60_000, bucket: "1d" },
};

function parseRange(raw: string | string[] | undefined, fallback: RangeKey): RangeKey {
  if (typeof raw === "string" && raw in RANGES) {
    return raw as RangeKey;
  }
  return fallback;
}

function overviewHref(range: RangeKey, model?: string): string {
  const q = new URLSearchParams();
  q.set("range", range);
  if (model) q.set("model", model);
  const qs = q.toString();
  return `/overview?${qs}`;
}

export default async function OverviewPage({
  searchParams,
}: PageProps<"/overview">): Promise<ReactNode> {
  const [auth, sp] = await Promise.all([requireAuth(), searchParams]);
  // The public demo shows recorded traffic that may be days old, so its visitors start on a wide range.
  const range = parseRange(sp.range, isDemoGuest(auth.me.user.email) ? "30d" : "1h");
  const selectedModel = typeof sp.model === "string" ? sp.model.trim() : "";
  const cfg = RANGES[range];

  // Round down to a 10s boundary so reloads within the Redis TTL share the same cache key.
  const nowMs = Math.floor(new Date().getTime() / 10_000) * 10_000;
  const to = new Date(nowMs).toISOString();
  const from = new Date(nowMs - cfg.ms).toISOString();

  let metrics: MetricsResponse | null = null;
  let evaluators: EvaluatorSummary[] = [];
  let failures: EvalFailure[] = [];
  let customers: TagBreakdown[] = [];
  let loadError: unknown = null;

  try {
    const [m, ev, fl, bd] = await Promise.all([
      getMetrics({
        from,
        to,
        bucket: cfg.bucket,
        model: selectedModel || undefined,
      }),
      getEvalsSummary({ from, to }),
      getEvalFailures({ from, to, limit: 10 }),
      getTagBreakdown({ tagPrefix: CUSTOMER_TAG_PREFIX, from, to }),
    ]);
    metrics = m;
    evaluators = ev.evaluators;
    failures = fl.failures;
    customers = bd.groups;
  } catch (err) {
    unstable_rethrow(err);
    loadError = err;
  }

  const points = metrics?.points ?? [];
  const totalTraces = points.reduce((s, p) => s + p.traceCount, 0);
  const totalErrors = points.reduce((s, p) => s + p.errorCount, 0);
  const totalTokens = points.reduce((s, p) => s + p.totalTokens, 0);
  const totalCost = points.reduce((s, p) => s + p.costUsd, 0);
  const peakP95 = Math.max(...points.map((p) => p.p95LatencyMs), 0);
  const errPct = totalTraces > 0 ? (totalErrors / totalTraces) * 100 : 0;
  const customerSpend = customers.reduce((s, c) => s + c.costUsd, 0);

  return (
    <AppShell auth={auth} active="overview">
      <div className="page-head">
        <div>
          <h1>Overview</h1>
          <p className="muted">
            Telemetry rollups for {auth.activeProject?.name ?? "your project"} ({cfg.bucket} buckets)
          </p>
        </div>

        <div className="filter-bar">
          <div className="segmented" role="group" aria-label="Time range">
            {(Object.keys(RANGES) as RangeKey[]).map((rk) => (
              <Link
                key={rk}
                href={overviewHref(rk, selectedModel || undefined)}
                className={rk === range ? "active" : undefined}
              >
                {RANGES[rk].label}
              </Link>
            ))}
          </div>

          <form method="GET" action="/overview" className="filter-bar">
            <input type="hidden" name="range" value={range} />
            <label htmlFor="overview-model" className="sr-only">
              Filter by model
            </label>
            <select
              id="overview-model"
              name="model"
              defaultValue={selectedModel}
              aria-label="Filter by model"
            >
              <option value="">All models</option>
              {(metrics?.models ?? []).map((m) => (
                <option key={m} value={m}>
                  {m}
                </option>
              ))}
              {selectedModel && !(metrics?.models ?? []).includes(selectedModel) && (
                <option value={selectedModel}>{selectedModel}</option>
              )}
            </select>
            <button type="submit" className="btn btn-sm">
              Apply
            </button>
          </form>
        </div>
      </div>

      {loadError ? (
        <ErrorState error={loadError} />
      ) : (
        <div className="stack-lg">
          <section className="stack-md" aria-labelledby="attention-heading">
            <div>
              <h2 id="attention-heading">Needs attention</h2>
              <p className="muted">
                The newest failed checks in this window. Open one to see the exact prompt and reply.
              </p>
            </div>
            {failures.length === 0 ? (
              <div className="card state">
                <p className="muted">No failed checks in this window.</p>
              </div>
            ) : (
              <div className="card table-wrap">
                <table>
                  <thead>
                    <tr>
                      <th>Check</th>
                      <th>Found</th>
                      <th>User</th>
                      <th>Session</th>
                      <th>When</th>
                      <th className="num">Trace</th>
                    </tr>
                  </thead>
                  <tbody>
                    {failures.map((f) => (
                      <tr key={`${f.traceId}-${f.spanId}-${f.evaluator}`}>
                        <td>
                          <span className="badge error">{f.evaluator}</span>
                        </td>
                        <td>{readableLabel(f.label)}</td>
                        <td className="mono">{f.userId || "-"}</td>
                        <td>
                          {f.sessionId ? (
                            <Link
                              href={`/sessions/${encodeURIComponent(f.sessionId)}`}
                              className="mono"
                            >
                              {f.sessionId}
                            </Link>
                          ) : (
                            <span className="muted">-</span>
                          )}
                        </td>
                        <td>{formatTime(f.createdAt)}</td>
                        <td className="num">
                          <Link href={`/traces/${f.traceId}`}>Open trace</Link>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </section>

          <section className="kpi-strip" aria-label="Summary totals">
            <div className="card kpi-cell">
              <span className="kpi-label">Traces</span>
              <span className="kpi-value">{formatNumber(totalTraces)}</span>
            </div>
            <div className="card kpi-cell">
              <span className="kpi-label">Error rate</span>
              <span className="kpi-value">{errPct.toFixed(1)}%</span>
            </div>
            <div className="card kpi-cell">
              <span className="kpi-label">Peak p95 latency</span>
              <span className="kpi-value">{formatDuration(peakP95)}</span>
            </div>
            <div className="card kpi-cell">
              <span className="kpi-label">Tokens</span>
              <span className="kpi-value">{formatNumber(totalTokens)}</span>
            </div>
            <div className="card kpi-cell">
              <span className="kpi-label">Total spend</span>
              <span className="kpi-value">{formatCost(totalCost)}</span>
            </div>
          </section>

          <section className="charts-grid">
            <TraceVolumeChart points={points} />
            <ErrorRateChart points={points} />
            <LatencyChart points={points} />
            <CostChart points={points} />
          </section>

          <section className="stack-md" aria-labelledby="customers-heading">
            <div>
              <h2 id="customers-heading">Spend by customer</h2>
              <p className="muted">
                Traces tagged <code className="mono">{CUSTOMER_TAG_PREFIX}&lt;name&gt;</code>, all
                models, highest spend first
              </p>
            </div>
            {customers.length === 0 ? (
              <div className="card state">
                <p className="muted">
                  No traces tagged <code className="mono">{CUSTOMER_TAG_PREFIX}&lt;name&gt;</code> in
                  this window. Add the tag when you open a trace to see spend per customer.
                </p>
              </div>
            ) : (
              <div className="card table-wrap">
                <table>
                  <thead>
                    <tr>
                      <th>Customer</th>
                      <th className="num">Traces</th>
                      <th className="num">Errors</th>
                      <th className="num">p95 latency</th>
                      <th className="num">Spend</th>
                      <th className="num">Share</th>
                    </tr>
                  </thead>
                  <tbody>
                    {customers.map((c) => (
                      <tr key={c.tag}>
                        <td>
                          <strong>{c.value}</strong>
                        </td>
                        <td className="num">{formatNumber(c.traceCount)}</td>
                        <td className="num">{formatNumber(c.errorCount)}</td>
                        <td className="num">{formatDuration(c.p95LatencyMs)}</td>
                        <td className="num">{formatCost(c.costUsd)}</td>
                        <td className="num">
                          {customerSpend > 0
                            ? `${((c.costUsd / customerSpend) * 100).toFixed(0)}%`
                            : "-"}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </section>

          <section className="stack-md">
            <div>
              <h2>Evaluator scores</h2>
              <p className="muted">
                All evaluators score from 0 to 1 where 1 is healthy and below 0.5 counts as a failure
              </p>
            </div>
            {evaluators.length === 0 ? (
              <div className="card state">
                <p className="muted">
                  No evaluation scores recorded in this window yet. Send generation spans with{" "}
                  <code className="mono">examples/chatbot.py</code> or{" "}
                  <code className="mono">examples/chatbot.ts</code>.
                </p>
              </div>
            ) : (
              <div className="eval-cards">
                {evaluators.map((ev) => {
                  const pct = Math.max(0, Math.min(100, ev.avgScore * 100));
                  return (
                    <div key={ev.evaluator} className="card eval-card">
                      <div className="eval-card-top">
                        <strong>{ev.evaluator}</strong>
                        <ScoreBadge score={ev.avgScore} />
                      </div>
                      <div className="eval-meter" aria-hidden="true">
                        <div
                          className={`eval-meter-fill ${ev.avgScore < 0.5 ? "low" : ""}`}
                          style={{ width: `${pct}%` }}
                        />
                      </div>
                      <div className="eval-card-stats num">
                        <span>{formatNumber(ev.count)} scored</span>
                        <span>{formatNumber(ev.failCount)} failed</span>
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
          </section>
        </div>
      )}
    </AppShell>
  );
}
