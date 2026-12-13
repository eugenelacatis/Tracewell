"use client";

import type { ReactNode } from "react";
import { useActionState, useState } from "react";
import {
  type ActionState,
  deleteAlertRuleAction,
  saveAlertRuleAction,
  toggleAlertRuleAction,
} from "@/app/actions";
import type { AlertChannel, AlertMetric, AlertRule } from "@/lib/types";

const initialState: ActionState = {};

function RuleForm({
  existing,
  onCancel,
}: {
  existing?: AlertRule;
  onCancel?: () => void;
}): ReactNode {
  const [channel, setChannel] = useState<AlertChannel>(existing?.channel ?? "slack");
  const [metric, setMetric] = useState<AlertMetric>(existing?.metric ?? "cost_usd");
  const [state, action, pending] = useActionState(
    async (prev: ActionState, fd: FormData): Promise<ActionState> => {
      const next = await saveAlertRuleAction(prev, fd);
      if (next.ok && onCancel) {
        onCancel();
      }
      return next;
    },
    initialState,
  );

  return (
    <form action={action} className="rule-form">
      {existing && <input type="hidden" name="id" value={existing.id} />}
      <input
        type="hidden"
        name="enabled"
        value={existing ? String(existing.enabled) : "true"}
      />
      {state.error && (
        <div className="banner error" role="alert">
          {state.error}
        </div>
      )}
      <div className="form-grid">
        <div className="field">
          <label htmlFor={`rule-name-${existing?.id ?? "new"}`}>Rule name</label>
          <input
            id={`rule-name-${existing?.id ?? "new"}`}
            name="name"
            type="text"
            required
            placeholder="Cost over $1 in 5m"
            defaultValue={existing?.name ?? ""}
          />
        </div>
        <div className="field">
          <label htmlFor={`rule-metric-${existing?.id ?? "new"}`}>Metric</label>
          <select
            id={`rule-metric-${existing?.id ?? "new"}`}
            name="metric"
            value={metric}
            onChange={(e) => setMetric(e.target.value as AlertMetric)}
          >
            <option value="cost_usd">cost_usd (sum USD)</option>
            <option value="error_rate">error_rate (0 to 1)</option>
            <option value="p95_latency_ms">p95_latency_ms (ms)</option>
          </select>
        </div>
        <div className="field">
          <label htmlFor={`rule-threshold-${existing?.id ?? "new"}`}>
            Threshold ({metric === "error_rate" ? "0..1" : metric === "cost_usd" ? "USD" : "ms"})
          </label>
          <input
            id={`rule-threshold-${existing?.id ?? "new"}`}
            name="threshold"
            type="number"
            step="any"
            min={0}
            max={metric === "error_rate" ? 1 : undefined}
            required
            defaultValue={existing?.threshold ?? 0.5}
          />
        </div>
        <div className="field">
          <label htmlFor={`rule-window-${existing?.id ?? "new"}`}>Window (s)</label>
          <input
            id={`rule-window-${existing?.id ?? "new"}`}
            name="windowSeconds"
            type="number"
            min={10}
            max={3600}
            required
            defaultValue={existing?.windowSeconds ?? 60}
          />
        </div>
        <div className="field">
          <label htmlFor={`rule-cooldown-${existing?.id ?? "new"}`}>Cooldown (s)</label>
          <input
            id={`rule-cooldown-${existing?.id ?? "new"}`}
            name="cooldownSeconds"
            type="number"
            min={10}
            required
            defaultValue={existing?.cooldownSeconds ?? 300}
          />
        </div>
        <div className="field">
          <label htmlFor={`rule-channel-${existing?.id ?? "new"}`}>Channel</label>
          <select
            id={`rule-channel-${existing?.id ?? "new"}`}
            name="channel"
            value={channel}
            onChange={(e) => setChannel(e.target.value as AlertChannel)}
          >
            <option value="slack">slack</option>
            <option value="webhook">webhook</option>
            <option value="log">log</option>
          </select>
        </div>
      </div>

      {channel !== "log" && (
        <div className="field">
          <label htmlFor={`rule-target-${existing?.id ?? "new"}`}>
            Target URL (https:// required)
          </label>
          <input
            id={`rule-target-${existing?.id ?? "new"}`}
            name="target"
            type="url"
            required
            placeholder="https://hooks.slack.com/services/..."
            defaultValue={existing?.target ?? ""}
          />
        </div>
      )}

      <div className="row-actions">
        <button type="submit" className="btn btn-primary" disabled={pending}>
          {pending ? "Saving..." : existing ? "Save changes" : "Create rule"}
        </button>
        {onCancel && (
          <button type="button" className="btn btn-ghost" onClick={onCancel}>
            Cancel
          </button>
        )}
      </div>
    </form>
  );
}

export function AlertsManager({
  rules,
  readOnly = false,
}: {
  rules: AlertRule[];
  readOnly?: boolean;
}): ReactNode {
  const [showCreate, setShowCreate] = useState(!readOnly && rules.length === 0);
  const [editingId, setEditingId] = useState<string | null>(null);

  return (
    <section className="stack-md">
      <div className="section-bar">
        <div>
          <h2>Alert rules</h2>
          <p className="muted">
            {readOnly
              ? "Evaluated every 10s by alerter. Read-only in the public demo."
              : "Evaluated every 10s by alerter; changes sync within 30s"}
          </p>
        </div>
        {!readOnly && !showCreate && (
          <button
            type="button"
            className="btn btn-primary"
            onClick={() => setShowCreate(true)}
          >
            New alert rule
          </button>
        )}
      </div>

      {showCreate && (
        <div className="card panel">
          <h2>Create alert rule</h2>
          <RuleForm onCancel={() => setShowCreate(false)} />
        </div>
      )}

      {rules.length === 0 ? (
        <div className="card state">
          <p className="muted">No alert rules configured for this project yet.</p>
        </div>
      ) : (
        <div className="card table-wrap">
          <table>
            <thead>
              <tr>
                <th>Name</th>
                <th>Condition</th>
                <th className="num">Window</th>
                <th className="num">Cooldown</th>
                <th>Channel</th>
                <th>State</th>
                {!readOnly && <th className="num">Actions</th>}
              </tr>
            </thead>
            <tbody>
              {rules.map((r) =>
                editingId === r.id ? (
                  <tr key={r.id}>
                    <td colSpan={readOnly ? 6 : 7} className="inline-editor">
                      <RuleForm existing={r} onCancel={() => setEditingId(null)} />
                    </td>
                  </tr>
                ) : (
                  <tr key={r.id}>
                    <td>
                      <strong>{r.name}</strong>
                    </td>
                    <td className="num">
                      {r.metric} &gt; {r.threshold}
                    </td>
                    <td className="num">{r.windowSeconds}s</td>
                    <td className="num">{r.cooldownSeconds}s</td>
                    <td>
                      <span className="badge neutral">{r.channel}</span>
                    </td>
                    <td>
                      <span className={`badge ${r.enabled ? "ok" : "neutral"}`}>
                        {r.enabled ? "Enabled" : "Paused"}
                      </span>
                    </td>
                    {!readOnly && (
                      <td className="num">
                        <div className="inline-btns">
                          <form action={toggleAlertRuleAction}>
                            <input type="hidden" name="id" value={r.id} />
                            <input
                              type="hidden"
                              name="enabled"
                              value={String(!r.enabled)}
                            />
                            <button type="submit" className="btn btn-sm">
                              {r.enabled ? "Disable" : "Enable"}
                            </button>
                          </form>
                          <button
                            type="button"
                            className="btn btn-sm"
                            onClick={() => setEditingId(r.id)}
                          >
                            Edit
                          </button>
                          <form action={deleteAlertRuleAction}>
                            <input type="hidden" name="id" value={r.id} />
                            <button type="submit" className="btn btn-sm btn-danger">
                              Delete
                            </button>
                          </form>
                        </div>
                      </td>
                    )}
                  </tr>
                ),
              )}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}
