import type { ReactNode } from "react";
import type { MetricPoint } from "@/lib/types";
import { formatCost, formatDuration, formatNumber } from "@/lib/format";

const W = 520;
const H = 160;
const PAD_X = 8;
const PAD_TOP = 12;
const PAD_BOTTOM = 24;
const PLOT_W = W - PAD_X * 2;
const PLOT_H = H - PAD_TOP - PAD_BOTTOM;

// Ranges longer than a day are labelled by date; a clock time alone would be ambiguous.
function timeTick(iso: string, byDate: boolean): string {
  const d = new Date(iso);
  if (byDate) {
    return d.toLocaleDateString("en-US", { timeZone: "UTC", month: "short", day: "numeric" });
  }
  return d.toLocaleTimeString("en-US", {
    timeZone: "UTC",
    hour: "2-digit",
    minute: "2-digit",
    hour12: false,
  });
}

function AxisTicks({ points }: { points: MetricPoint[] }): ReactNode {
  if (points.length === 0) return null;
  const first = points[0];
  const mid = points[Math.floor(points.length / 2)];
  const last = points[points.length - 1];
  const byDate = Date.parse(last.t) - Date.parse(first.t) > 24 * 60 * 60_000;
  return (
    <>
      <line
        x1={PAD_X}
        y1={PAD_TOP + PLOT_H}
        x2={W - PAD_X}
        y2={PAD_TOP + PLOT_H}
        className="chart-axis"
      />
      <line
        x1={PAD_X}
        y1={PAD_TOP + PLOT_H / 2}
        x2={W - PAD_X}
        y2={PAD_TOP + PLOT_H / 2}
        className="chart-grid"
      />
      <text x={PAD_X} y={H - 6} className="chart-tick" textAnchor="start">
        {timeTick(first.t, byDate)}
      </text>
      {points.length > 4 && (
        <text x={W / 2} y={H - 6} className="chart-tick" textAnchor="middle">
          {timeTick(mid.t, byDate)}
        </text>
      )}
      <text x={W - PAD_X} y={H - 6} className="chart-tick" textAnchor="end">
        {timeTick(last.t, byDate)}
      </text>
    </>
  );
}

function linePath(values: number[], maxVal: number): string {
  if (values.length === 0) return "";
  const safeMax = maxVal > 0 ? maxVal : 1;
  return values
    .map((v, i) => {
      const x =
        values.length === 1
          ? W / 2
          : PAD_X + (i / (values.length - 1)) * PLOT_W;
      const y = PAD_TOP + PLOT_H - Math.min(Math.max(v / safeMax, 0), 1) * PLOT_H;
      return `${i === 0 ? "M" : "L"}${x.toFixed(1)},${y.toFixed(1)}`;
    })
    .join(" ");
}

function areaPath(values: number[], maxVal: number): string {
  const stroke = linePath(values, maxVal);
  if (!stroke || values.length < 2) return "";
  const base = (PAD_TOP + PLOT_H).toFixed(1);
  return `${stroke} L${(W - PAD_X).toFixed(1)},${base} L${PAD_X.toFixed(1)},${base} Z`;
}

export function TraceVolumeChart({ points }: { points: MetricPoint[] }): ReactNode {
  const total = points.reduce((s, p) => s + p.traceCount, 0);
  const maxCount = Math.max(...points.map((p) => p.traceCount), 1);
  const slotW = points.length > 0 ? PLOT_W / points.length : PLOT_W;
  const barW = Math.max(Math.min(slotW - 2, 16), 2);

  return (
    <div className="card chart-card">
      <div className="chart-head">
        <div>
          <h2>Trace volume</h2>
          <p className="muted">Accepted traces per bucket, errors highlighted</p>
        </div>
        <div className="chart-stat num">{formatNumber(total)}</div>
      </div>
      <svg viewBox={`0 0 ${W} ${H}`} className="chart-svg" role="img">
        <title>Trace volume over time</title>
        <AxisTicks points={points} />
        {points.map((p, i) => {
          const x = PAD_X + i * slotW + (slotW - barW) / 2;
          const totalH = (p.traceCount / maxCount) * PLOT_H;
          const errH = (p.errorCount / maxCount) * PLOT_H;
          const yTop = PAD_TOP + PLOT_H - totalH;
          const yErr = PAD_TOP + PLOT_H - errH;
          return (
            <g key={p.t}>
              {totalH > 0 && (
                <rect
                  x={x}
                  y={yTop}
                  width={barW}
                  height={Math.max(totalH, 1.5)}
                  rx={1.5}
                  className="chart-bar"
                />
              )}
              {errH > 0 && (
                <rect
                  x={x}
                  y={yErr}
                  width={barW}
                  height={Math.max(errH, 1.5)}
                  rx={1.5}
                  className="chart-bar-err"
                />
              )}
            </g>
          );
        })}
      </svg>
    </div>
  );
}

export function ErrorRateChart({ points }: { points: MetricPoint[] }): ReactNode {
  const rates = points.map((p) => (p.traceCount > 0 ? (p.errorCount / p.traceCount) * 100 : 0));
  const totalTraces = points.reduce((s, p) => s + p.traceCount, 0);
  const totalErrors = points.reduce((s, p) => s + p.errorCount, 0);
  const overallPct = totalTraces > 0 ? (totalErrors / totalTraces) * 100 : 0;
  const maxPct = Math.max(...rates, 10);

  return (
    <div className="card chart-card">
      <div className="chart-head">
        <div>
          <h2>Error rate</h2>
          <p className="muted">Share of traces with at least one error span</p>
        </div>
        <div className="chart-stat num">{overallPct.toFixed(1)}%</div>
      </div>
      <svg viewBox={`0 0 ${W} ${H}`} className="chart-svg" role="img">
        <title>Error rate percentage over time</title>
        <AxisTicks points={points} />
        {points.length > 1 && <path d={areaPath(rates, maxPct)} className="chart-area-err" />}
        {points.length > 1 && <path d={linePath(rates, maxPct)} className="chart-line-err" />}
      </svg>
    </div>
  );
}

export function LatencyChart({ points }: { points: MetricPoint[] }): ReactNode {
  const p95s = points.map((p) => p.p95LatencyMs);
  const p50s = points.map((p) => p.p50LatencyMs);
  const peakP95 = Math.max(...p95s, 0);
  const scaleMax = Math.max(peakP95, 100);

  return (
    <div className="card chart-card">
      <div className="chart-head">
        <div>
          <h2>Latency (p95 / p50)</h2>
          <p className="muted">Solid line shows p95, dashed line shows p50</p>
        </div>
        <div className="chart-stat num">{formatDuration(peakP95)} peak</div>
      </div>
      <svg viewBox={`0 0 ${W} ${H}`} className="chart-svg" role="img">
        <title>p95 and p50 trace latency over time</title>
        <AxisTicks points={points} />
        {points.length > 1 && <path d={linePath(p50s, scaleMax)} className="chart-line-muted" />}
        {points.length > 1 && <path d={linePath(p95s, scaleMax)} className="chart-line-accent" />}
      </svg>
    </div>
  );
}

export function CostChart({ points }: { points: MetricPoint[] }): ReactNode {
  const costs = points.map((p) => p.costUsd);
  const totalCost = costs.reduce((s, c) => s + c, 0);
  const maxBucketCost = Math.max(...costs, 0.0001);

  return (
    <div className="card chart-card">
      <div className="chart-head">
        <div>
          <h2>LLM spend</h2>
          <p className="muted">Generation cost summed per bucket</p>
        </div>
        <div className="chart-stat num">{formatCost(totalCost)}</div>
      </div>
      <svg viewBox={`0 0 ${W} ${H}`} className="chart-svg" role="img">
        <title>LLM cost in USD over time</title>
        <AxisTicks points={points} />
        {points.length > 1 && <path d={areaPath(costs, maxBucketCost)} className="chart-area-ok" />}
        {points.length > 1 && <path d={linePath(costs, maxBucketCost)} className="chart-line-ok" />}
      </svg>
    </div>
  );
}
