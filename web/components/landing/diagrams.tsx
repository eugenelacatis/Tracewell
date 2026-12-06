import type { ReactNode } from "react";
import styles from "./diagrams.module.css";

/*
 * Two small diagrams for the "What you get" points. Both reuse the hero's batch-cell vocabulary:
 * a filled slot is handled, a dashed slot is refused or missing. They illustrate the mechanism and
 * carry no figures; the paragraph beside each one holds the real numbers. Decorative, so hidden
 * from assistive tech.
 */

const LANE_CELLS = 16;
const LIMIT_AFTER = 8;

/** Per-project rate limit: one lane is flooded past its limit and refused, the other doesn't notice. */
export function LimitLanes(): ReactNode {
  const cells = Array.from({ length: LANE_CELLS }, (_, i) => i);
  return (
    <div className={styles.panel} aria-hidden="true">
      <div className={styles.lanes}>
        <div className={styles.lane}>
          {cells.map((i) => (
            <span key={i} className={i < LIMIT_AFTER ? styles.cell : `${styles.cell} ${styles.refused}`} />
          ))}
        </div>
        <div className={styles.lane}>
          {cells.map((i) => (
            <span key={i} className={styles.cell} />
          ))}
        </div>
        <span className={styles.limit} />
      </div>
    </div>
  );
}

// Bar heights out of 120. The last three cross the threshold at 72.
const BARS = [34, 42, 38, 46, 40, 44, 48, 42, 52, 58, 64, 88, 98, 110];
const THRESHOLD = 72;
const BAR_W = 14;
const BAR_STEP = 22.6;
const BASE = 124;

/** Alert rule: a sliding window over a metric, with the bars that crossed the threshold marked. */
export function WindowBars(): ReactNode {
  const windowStart = (BARS.length - 5) * BAR_STEP - 4;
  const windowEnd = BARS.length * BAR_STEP - (BAR_STEP - BAR_W) + 4;
  return (
    <div className={styles.panel} aria-hidden="true">
      <svg className={styles.chart} viewBox="0 0 320 140" preserveAspectRatio="xMidYMid meet">
        <line
          className={styles.threshold}
          x1="0"
          x2="320"
          y1={BASE - THRESHOLD}
          y2={BASE - THRESHOLD}
        />
        {BARS.map((h, i) => (
          <rect
            key={i}
            className={h > THRESHOLD ? styles.barOver : styles.bar}
            x={i * BAR_STEP}
            y={BASE - h}
            width={BAR_W}
            height={h}
            rx="3"
          />
        ))}
        <path
          className={styles.bracket}
          d={`M${windowStart} ${BASE + 6}v6H${windowEnd}v-6`}
          fill="none"
        />
      </svg>
    </div>
  );
}
