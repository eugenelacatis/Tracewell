"use client";

import type { CSSProperties, ReactNode } from "react";
import { useState } from "react";
import styles from "./sequence-ribbon.module.css";

const BATCHES = Array.from({ length: 12 }, (_, i) => i + 1);
const MISSING = 7;

/**
 * Hero illustration of the integrity check: one SDK process sends batches 1 to 12, batch 7 never
 * reaches storage, then `dlq-replay replay` restores it and the run reads contiguous.
 * Plays once on load; "Replay again" remounts the track to play it from the start.
 */
export function SequenceRibbon(): ReactNode {
  const [run, setRun] = useState(0);

  return (
    <figure
      key={run}
      className={styles.ribbon}
      // The first run waits for the hero entrance to settle; "Replay again" starts at once.
      style={{ "--t0": run === 0 ? "1250ms" : "0ms" } as CSSProperties}
    >
      <div className={styles.meta}>
        <span>Batches sent by one SDK process</span>
        <span className={styles.status} aria-hidden="true">
          <span className={styles.statusGap}>Batch {MISSING} missing</span>
          <span className={styles.statusOk}>Contiguous</span>
        </span>
      </div>
      <div
        className={styles.track}
        role="img"
        aria-label={`Batches 1 to 12 from one SDK process. Batch ${MISSING} never reaches storage, then dlq-replay restores it and the run is contiguous.`}
      >
        {BATCHES.map((n) => (
          <span
            key={n}
            className={n === MISSING ? `${styles.cell} ${styles.gap}` : styles.cell}
            style={{ "--i": n - 1 } as CSSProperties}
          >
            {n}
          </span>
        ))}
      </div>
      <figcaption className={styles.foot}>
        <code className={styles.cmd}>$ dlq-replay replay</code>
        <button type="button" className={styles.again} onClick={() => setRun((r) => r + 1)}>
          Replay again
        </button>
      </figcaption>
    </figure>
  );
}
