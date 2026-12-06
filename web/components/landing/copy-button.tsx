"use client";

import type { ReactNode } from "react";
import { useEffect, useRef, useState } from "react";

interface CopyButtonProps {
  text: string;
  className?: string;
}

/** Copies the code block's text. The label reads "Copied" for two seconds afterwards. */
export function CopyButton({ text, className }: CopyButtonProps): ReactNode {
  const [copied, setCopied] = useState(false);
  const timer = useRef<number | undefined>(undefined);

  useEffect(() => () => window.clearTimeout(timer.current), []);

  async function copy(): Promise<void> {
    try {
      if (navigator.clipboard) {
        await navigator.clipboard.writeText(text);
      } else {
        // The demo cluster serves plain HTTP, where the async clipboard API doesn't exist.
        const area = document.createElement("textarea");
        area.value = text;
        area.style.position = "fixed";
        area.style.opacity = "0";
        document.body.appendChild(area);
        area.select();
        const ok = document.execCommand("copy");
        area.remove();
        if (!ok) return;
      }
      setCopied(true);
      window.clearTimeout(timer.current);
      timer.current = window.setTimeout(() => setCopied(false), 2000);
    } catch {
      // Clipboard access can be refused by permissions. The code stays selectable.
    }
  }

  return (
    <button type="button" className={className} onClick={() => void copy()} aria-live="polite">
      <svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
        <rect x="5.5" y="5.5" width="8" height="8" rx="1.5" stroke="currentColor" strokeWidth="1.3" />
        <path d="M10.5 3.5v-.5A1.5 1.5 0 0 0 9 1.5H3A1.5 1.5 0 0 0 1.5 3v6A1.5 1.5 0 0 0 3 10.5h.5" stroke="currentColor" strokeWidth="1.3" />
      </svg>
      {copied ? "Copied" : "Copy"}
    </button>
  );
}
