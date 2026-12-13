import type { ReactNode } from "react";
import Link from "next/link";
import { unstable_rethrow } from "next/navigation";
import { AlertsManager } from "@/components/alerts-manager";
import { AppShell } from "@/components/shell";
import { ErrorState } from "@/components/states";
import { isDemoGuest } from "@/lib/demo";
import { formatTime } from "@/lib/format";
import { listAlertEvents, listAlertRules, requireAuth } from "@/lib/query";
import type { AlertEventList, AlertRuleList } from "@/lib/types";

const PAGE_SIZE = 50;

function eventsHref(stack: string[], ruleId?: string): string {
  const q = new URLSearchParams();
  if (stack.length > 0) q.set("c", stack.join("."));
  if (ruleId) q.set("ruleId", ruleId);
  const qs = q.toString();
  return qs ? `/alerts?${qs}` : "/alerts";
}

export default async function AlertsPage({
  searchParams,
}: PageProps<"/alerts">): Promise<ReactNode> {
  const [auth, sp] = await Promise.all([requireAuth(), searchParams]);
  const c = typeof sp.c === "string" ? sp.c : "";
  const ruleId = typeof sp.ruleId === "string" && sp.ruleId ? sp.ruleId : undefined;
  const stack = c ? c.split(".") : [];

  let rulesData: AlertRuleList | null = null;
  let eventsData: AlertEventList | null = null;
  let loadError: unknown = null;
  // Public demo visitors all share one login, so rules are read-only for them, and each rule's
  // target (a Slack or webhook URL, which anyone could post to) never reaches their browser.
  const readOnly = isDemoGuest(auth.me.user.email);

  try {
    const [r, e] = await Promise.all([
      listAlertRules(),
      listAlertEvents({ cursor: stack.at(-1), limit: PAGE_SIZE, ruleId }),
    ]);
    rulesData = r;
    eventsData = e;
  } catch (err) {
    unstable_rethrow(err);
    loadError = err;
  }

  return (
    <AppShell auth={auth} active="alerts">
      <div className="page-head">
        <div>
          <h1>Alerts</h1>
          <p className="muted">
            Sliding-window cost, error rate and p95 latency rules for{" "}
            {auth.activeProject?.name ?? "project"}
          </p>
        </div>
      </div>

      {loadError ? (
        <ErrorState error={loadError} />
      ) : (
        <div className="stack-lg">
          <AlertsManager
            rules={(rulesData?.alertRules ?? []).map((rule) =>
              readOnly ? { ...rule, target: "" } : rule,
            )}
            readOnly={readOnly}
          />

          <section className="stack-md">
            <div className="section-bar">
              <div>
                <h2>Fired alert history</h2>
                <p className="muted">Audit events recorded by alerter before webhook delivery</p>
              </div>
              {ruleId && (
                <Link href="/alerts" className="btn btn-sm">
                  Show all rules
                </Link>
              )}
            </div>

            {(eventsData?.alertEvents.length ?? 0) === 0 && stack.length === 0 ? (
              <div className="card state">
                <p className="muted">No alerts have fired for this project yet.</p>
              </div>
            ) : (
              <>
                <div className="card table-wrap">
                  <table>
                    <thead>
                      <tr>
                        <th>Fired at</th>
                        <th>Rule</th>
                        <th>Metric</th>
                        <th className="num">Observed</th>
                        <th className="num">Threshold</th>
                        <th>Message</th>
                      </tr>
                    </thead>
                    <tbody>
                      {(eventsData?.alertEvents ?? []).map((ev) => (
                        <tr key={ev.id}>
                          <td>{formatTime(ev.firedAt)}</td>
                          <td>
                            <Link href={eventsHref([], ev.ruleId)}>{ev.ruleName}</Link>
                          </td>
                          <td>
                            <span className="badge error">{ev.metric}</span>
                          </td>
                          <td className="num">{ev.value.toFixed(4)}</td>
                          <td className="num">{ev.threshold.toFixed(4)}</td>
                          <td>{ev.message}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
                <div className="pager">
                  {stack.length > 0 ? (
                    <Link href={eventsHref(stack.slice(0, -1), ruleId)}>Previous</Link>
                  ) : (
                    <span>Previous</span>
                  )}
                  {eventsData?.nextCursor ? (
                    <Link href={eventsHref([...stack, eventsData.nextCursor], ruleId)}>Next</Link>
                  ) : (
                    <span>Next</span>
                  )}
                </div>
              </>
            )}
          </section>
        </div>
      )}
    </AppShell>
  );
}
