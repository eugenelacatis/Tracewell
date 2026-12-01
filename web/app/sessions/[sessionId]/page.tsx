import type { ReactNode } from "react";
import Link from "next/link";
import { notFound, unstable_rethrow } from "next/navigation";
import { AppShell } from "@/components/shell";
import { ErrorState, StatusBadge } from "@/components/states";
import { formatCost, formatDuration, formatNumber, formatTime } from "@/lib/format";
import { getSession, QueryError, requireAuth } from "@/lib/query";
import type { SessionDetail } from "@/lib/types";

type Props = PageProps<"/sessions/[sessionId]">;

export default async function SessionDetailPage({ params }: Props): Promise<ReactNode> {
  const [auth, { sessionId }] = await Promise.all([requireAuth(), params]);
  const decodedId = decodeURIComponent(sessionId);

  let data: SessionDetail;
  try {
    data = await getSession(decodedId);
  } catch (err) {
    unstable_rethrow(err);
    if (err instanceof QueryError && err.status === 404) {
      notFound();
    }
    return (
      <AppShell auth={auth} active="sessions">
        <p style={{ marginBottom: 14 }}>
          <Link href="/sessions">&larr; All sessions</Link>
        </p>
        <ErrorState error={err} />
      </AppShell>
    );
  }

  const { session, traces } = data;

  return (
    <AppShell auth={auth} active="sessions">
      <p style={{ marginBottom: 14 }}>
        <Link href="/sessions">&larr; All sessions</Link>
      </p>

      <div className="card trace-header">
        <h1 className="mono">{session.sessionId}</h1>
        <div className="stats num">
          <div>
            <span>User</span>
            {session.userId || "-"}
          </div>
          <div>
            <span>Traces</span>
            {formatNumber(session.traceCount)}
          </div>
          <div>
            <span>Errors</span>
            {formatNumber(session.errorCount)}
          </div>
          <div>
            <span>Total tokens</span>
            {formatNumber(session.totalTokens)}
          </div>
          <div>
            <span>Total spend</span>
            {formatCost(session.costUsd)}
          </div>
          <div>
            <span>First seen</span>
            {formatTime(session.firstSeen)}
          </div>
          <div>
            <span>Last seen</span>
            {formatTime(session.lastSeen)}
          </div>
        </div>
      </div>

      <section className="stack-sm">
        <h2>Session timeline (oldest first)</h2>
        {traces.length === 0 ? (
          <div className="card state muted">No traces in this session.</div>
        ) : (
          <div className="card timeline">
            {traces.map((t, idx) => (
              <div key={t.traceId} className="timeline-item">
                <span className="turn-index">{idx + 1}</span>
                <div className="stack-sm">
                  <div>
                    <Link href={`/traces/${t.traceId}`}>
                      <strong>{t.name || t.traceId}</strong>
                    </Link>{" "}
                    <StatusBadge status={t.status} />
                  </div>
                  <div className="muted num">
                    {formatTime(t.startTime)} ({formatDuration(t.durationMs)}, {t.spanCount} spans)
                  </div>
                </div>
                <div className="num" style={{ textAlign: "right" }}>
                  <div>{formatNumber(t.totalTokens)} tokens</div>
                  <div className="muted">{formatCost(t.costUsd)}</div>
                </div>
              </div>
            ))}
          </div>
        )}
      </section>
    </AppShell>
  );
}
