import type { ReactNode } from "react";
import { Suspense } from "react";
import Link from "next/link";
import { unstable_rethrow } from "next/navigation";
import { AppShell } from "@/components/shell";
import { ErrorState, SkeletonRows } from "@/components/states";
import { formatCost, formatNumber, formatTime } from "@/lib/format";
import { listSessions, requireAuth } from "@/lib/query";
import type { SessionList } from "@/lib/types";

const PAGE_SIZE = 50;

export default async function SessionsPage({
  searchParams,
}: PageProps<"/sessions">): Promise<ReactNode> {
  const auth = await requireAuth();
  return (
    <AppShell auth={auth} active="sessions">
      <div className="page-head">
        <div>
          <h1>Sessions</h1>
          <p className="muted">Multi-turn conversations grouped by SDK sessionId</p>
        </div>
      </div>
      <Suspense fallback={<SkeletonRows rows={6} cols={7} />}>
        <SessionTable searchParams={searchParams} />
      </Suspense>
    </AppShell>
  );
}

function pageHref(stack: string[]): string {
  return stack.length ? `/sessions?c=${stack.join(".")}` : "/sessions";
}

async function SessionTable({
  searchParams,
}: {
  searchParams: PageProps<"/sessions">["searchParams"];
}): Promise<ReactNode> {
  const { c } = await searchParams;
  const stack = typeof c === "string" && c ? c.split(".") : [];

  let data: SessionList;
  try {
    data = await listSessions({ cursor: stack.at(-1), limit: PAGE_SIZE });
  } catch (err) {
    unstable_rethrow(err);
    return <ErrorState error={err} />;
  }

  if (data.sessions.length === 0 && stack.length === 0) {
    return (
      <div className="card state">
        <h2>No sessions yet</h2>
        <p className="muted">
          Traces with a non-empty <code className="mono">session_id</code> are grouped here automatically.
        </p>
      </div>
    );
  }

  return (
    <>
      <div className="card table-wrap">
        <table>
          <thead>
            <tr>
              <th>Session ID</th>
              <th>User</th>
              <th className="num">Traces</th>
              <th className="num">Errors</th>
              <th className="num">Tokens</th>
              <th className="num">Cost</th>
              <th>Last seen</th>
            </tr>
          </thead>
          <tbody>
            {data.sessions.map((s) => (
              <tr key={s.sessionId}>
                <td>
                  <Link href={`/sessions/${encodeURIComponent(s.sessionId)}`} className="mono">
                    {s.sessionId}
                  </Link>
                </td>
                <td>{s.userId || <span className="muted">-</span>}</td>
                <td className="num">{formatNumber(s.traceCount)}</td>
                <td className="num">
                  {s.errorCount > 0 ? (
                    <span className="badge error">{s.errorCount}</span>
                  ) : (
                    <span className="muted">0</span>
                  )}
                </td>
                <td className="num">{formatNumber(s.totalTokens)}</td>
                <td className="num">{formatCost(s.costUsd)}</td>
                <td>{formatTime(s.lastSeen)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <div className="pager">
        {stack.length > 0 ? (
          <Link href={pageHref(stack.slice(0, -1))}>Previous</Link>
        ) : (
          <span>Previous</span>
        )}
        {data.nextCursor ? (
          <Link href={pageHref([...stack, data.nextCursor])}>Next</Link>
        ) : (
          <span>Next</span>
        )}
      </div>
    </>
  );
}
