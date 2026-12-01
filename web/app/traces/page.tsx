import type { ReactNode } from "react";
import { Suspense } from "react";
import Link from "next/link";
import { unstable_rethrow } from "next/navigation";
import { AppShell } from "@/components/shell";
import { ErrorState, SkeletonRows, StatusBadge } from "@/components/states";
import { formatCost, formatDuration, formatNumber, formatTime } from "@/lib/format";
import { listTraces, requireAuth } from "@/lib/query";
import type { TraceList } from "@/lib/types";

const PAGE_SIZE = 50;

export default async function TracesPage({
  searchParams,
}: PageProps<"/traces">): Promise<ReactNode> {
  const auth = await requireAuth();
  return (
    <AppShell auth={auth} active="traces">
      <div className="page-head">
        <div>
          <h1>Traces</h1>
          <p className="muted">Newest traces first across {auth.activeProject?.name ?? "project"}</p>
        </div>
      </div>
      <Suspense fallback={<SkeletonRows rows={8} cols={8} />}>
        <TraceTable searchParams={searchParams} />
      </Suspense>
    </AppShell>
  );
}

function pageHref(stack: string[], from?: string, to?: string): string {
  const q = new URLSearchParams();
  if (stack.length > 0) q.set("c", stack.join("."));
  if (from) q.set("from", from);
  if (to) q.set("to", to);
  const qs = q.toString();
  return qs ? `/traces?${qs}` : "/traces";
}

async function TraceTable({
  searchParams,
}: {
  searchParams: PageProps<"/traces">["searchParams"];
}): Promise<ReactNode> {
  const sp = await searchParams;
  const c = typeof sp.c === "string" ? sp.c : "";
  const from = typeof sp.from === "string" && sp.from ? sp.from : undefined;
  const to = typeof sp.to === "string" && sp.to ? sp.to : undefined;
  const stack = c ? c.split(".") : [];

  let data: TraceList;
  try {
    data = await listTraces({
      cursor: stack.at(-1),
      limit: PAGE_SIZE,
      from,
      to,
    });
  } catch (err) {
    unstable_rethrow(err);
    return <ErrorState error={err} />;
  }

  return (
    <div className="stack-md">
      {(from || to) && (
        <div className="card panel section-bar">
          <div>
            <strong>Filtered time window:</strong>{" "}
            <span className="muted">
              {from ? formatTime(from) : "beginning"} to {to ? formatTime(to) : "now"}
            </span>
          </div>
          <Link href="/traces" className="btn btn-sm">
            Clear filter
          </Link>
        </div>
      )}

      {data.traces.length === 0 && stack.length === 0 ? (
        <div className="card state">
          <h2>No traces found</h2>
          <p className="muted">Send traces through the gateway on port 8080, then refresh:</p>
          <pre className="mono">
            {"cd sdk/python\nTRACEWELL_HOST=http://localhost:8080 TRACEWELL_API_KEY=tw_dev_localkey \\\n  uv run python ../../examples/chatbot.py --fake --count 5"}
          </pre>
        </div>
      ) : (
        <>
          <div className="card table-wrap">
            <table>
              <thead>
                <tr>
                  <th>Name</th>
                  <th>Session</th>
                  <th>Start time</th>
                  <th className="num">Duration</th>
                  <th>Status</th>
                  <th className="num">Spans</th>
                  <th className="num">Tokens</th>
                  <th className="num">Cost</th>
                </tr>
              </thead>
              <tbody>
                {data.traces.map((t) => (
                  <tr key={t.traceId}>
                    <td>
                      <Link href={`/traces/${t.traceId}`}>{t.name || t.traceId}</Link>
                    </td>
                    <td>
                      {t.sessionId ? (
                        <Link href={`/sessions/${encodeURIComponent(t.sessionId)}`} className="mono">
                          {t.sessionId}
                        </Link>
                      ) : (
                        <span className="muted">-</span>
                      )}
                    </td>
                    <td>{formatTime(t.startTime)}</td>
                    <td className="num">{formatDuration(t.durationMs)}</td>
                    <td>
                      <StatusBadge status={t.status} />
                    </td>
                    <td className="num">{t.spanCount}</td>
                    <td className="num">{formatNumber(t.totalTokens)}</td>
                    <td className="num">{formatCost(t.costUsd)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <div className="pager">
            {stack.length > 0 ? (
              <Link href={pageHref(stack.slice(0, -1), from, to)}>Previous</Link>
            ) : (
              <span>Previous</span>
            )}
            {data.nextCursor ? (
              <Link href={pageHref([...stack, data.nextCursor], from, to)}>Next</Link>
            ) : (
              <span>Next</span>
            )}
          </div>
        </>
      )}
    </div>
  );
}
