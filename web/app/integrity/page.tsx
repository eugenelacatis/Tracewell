import type { ReactNode } from "react";
import { unstable_rethrow } from "next/navigation";
import { RefreshButton } from "@/components/refresh-button";
import { AppShell } from "@/components/shell";
import { ErrorState } from "@/components/states";
import { formatNumber, formatTime } from "@/lib/format";
import { getIntegrity, requireAuth } from "@/lib/query";
import type { ConsumerLag, IntegrityResponse } from "@/lib/types";

function lagDisplay(lag: ConsumerLag | null, group: keyof ConsumerLag): string {
  const v = lag?.[group];
  return v === null || v === undefined ? "—" : formatNumber(v);
}

export default async function IntegrityPage(): Promise<ReactNode> {
  const auth = await requireAuth();

  let data: IntegrityResponse | null = null;
  let loadError: unknown = null;

  try {
    data = await getIntegrity();
  } catch (err) {
    unstable_rethrow(err);
    loadError = err;
  }

  const summary = data?.summary;
  const instances = data?.instances ?? [];
  const lag = data?.consumerLag ?? null;

  return (
    <AppShell auth={auth} active="integrity">
      <div className="page-head">
        <div>
          <h1>Integrity</h1>
          <p className="muted">
            Live batch sequence completeness and Kafka pipeline health for{" "}
            {auth.activeProject?.name ?? "your project"}
          </p>
        </div>
        <RefreshButton />
      </div>

      {loadError ? (
        <ErrorState error={loadError} />
      ) : summary ? (
        <div className="stack-lg">
          <section className="kpi-strip" aria-label="Integrity summary">
            <div className="card kpi-cell">
              <span className="kpi-label">Active SDK instances</span>
              <span className="kpi-value">{formatNumber(summary.sdkInstances)}</span>
            </div>
            <div className="card kpi-cell">
              <span className="kpi-label">Stored / expected batches</span>
              <span className="kpi-value">
                {formatNumber(summary.storedBatches)} / {formatNumber(summary.expectedBatches)}
              </span>
            </div>
            <div className="card kpi-cell">
              <span className="kpi-label">Open gaps</span>
              <span className={`kpi-value ${summary.openGaps > 0 ? "error" : "ok"}`}>
                {formatNumber(summary.openGaps)}
              </span>
            </div>
            <div className="card kpi-cell">
              <span className="kpi-label">Stored traces</span>
              <span className="kpi-value">{formatNumber(summary.storedTraces)}</span>
            </div>
            <div className="card kpi-cell">
              <span className="kpi-label">DLQ messages</span>
              <span
                className={`kpi-value ${
                  summary.dlqMessages === null
                    ? ""
                    : summary.dlqMessages > 0
                      ? "error"
                      : "ok"
                }`}
              >
                {summary.dlqMessages === null ? "—" : formatNumber(summary.dlqMessages)}
              </span>
            </div>
            <div className="card kpi-cell">
              <span className="kpi-label">Consumer lag</span>
              <div className="lag-list num">
                <span>
                  <span className="muted">writer</span> {lagDisplay(lag, "writer")}
                </span>
                <span>
                  <span className="muted">evals</span> {lagDisplay(lag, "evals")}
                </span>
                <span>
                  <span className="muted">alerter</span> {lagDisplay(lag, "alerter")}
                </span>
              </div>
            </div>
          </section>

          <section className="stack-md">
            <div>
              <h2>SDK instances</h2>
              <p className="muted">
                Newest 100 SDK processes by last ingested batch (sequence numbers start at 1)
              </p>
            </div>

            {instances.length === 0 ? (
              <div className="card state">
                <p className="muted">
                  No batches recorded in <code className="mono">tracewell.ingest_batches</code> for
                  this project yet.
                </p>
              </div>
            ) : (
              <div className="card table-wrap">
                <table>
                  <thead>
                    <tr>
                      <th>SDK instance</th>
                      <th className="num">Max seq</th>
                      <th className="num">Stored batches</th>
                      <th>Missing sequences</th>
                      <th className="num">Stored traces</th>
                      <th>Last seen</th>
                    </tr>
                  </thead>
                  <tbody>
                    {instances.map((inst) => {
                      const totalMissing = Math.max(0, inst.maxSeq - inst.storedBatches);
                      const extraMissing = Math.max(0, totalMissing - inst.missingSeqs.length);
                      return (
                        <tr key={inst.sdkInstanceId}>
                          <td className="mono">{inst.sdkInstanceId}</td>
                          <td className="num">{formatNumber(inst.maxSeq)}</td>
                          <td className="num">{formatNumber(inst.storedBatches)}</td>
                          <td className="gap-cell">
                            {inst.missingSeqs.length === 0 ? (
                              <span className="badge ok">contiguous</span>
                            ) : (
                              <div className="gap-badges">
                                {inst.missingSeqs.map((seq) => (
                                  <span key={seq} className="badge error num">
                                    #{seq}
                                  </span>
                                ))}
                                {extraMissing > 0 && (
                                  <span className="badge neutral num">
                                    +{formatNumber(extraMissing)} more
                                  </span>
                                )}
                              </div>
                            )}
                          </td>
                          <td className="num">{formatNumber(inst.storedTraces)}</td>
                          <td className="mono muted">{formatTime(inst.lastSeen)}</td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}
          </section>
        </div>
      ) : null}
    </AppShell>
  );
}
