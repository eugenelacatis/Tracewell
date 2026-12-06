"use client";

import type { ReactNode } from "react";
import { useEffect, useRef } from "react";

interface SmoothScrollProps {
  className?: string;
  children: ReactNode;
}

/**
 * Inertial scrolling for the landing page only. It adds no per-block animation: the page's one
 * authored moment is the hero entrance, which is plain CSS.
 *
 * GSAP is imported dynamically after hydration, so it never sits in the dashboard's bundle and never
 * blocks the landing page's first paint. It is skipped entirely for reduced motion, and smoothing
 * runs only for a fine pointer (mouse or trackpad); touch devices keep native scrolling.
 */
export function SmoothScroll({ className, children }: SmoothScrollProps): ReactNode {
  const wrapper = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (window.matchMedia("(prefers-reduced-motion: reduce)").matches) return;
    if (!window.matchMedia("(pointer: fine)").matches) return;

    let cancelled = false;
    let teardown: (() => void) | null = null;

    void (async () => {
      const [{ gsap }, { ScrollTrigger }, { ScrollSmoother }] = await Promise.all([
        import("gsap"),
        import("gsap/ScrollTrigger"),
        import("gsap/ScrollSmoother"),
      ]);
      const wrapperEl = wrapper.current;
      const contentEl = content.current;
      if (cancelled || !wrapperEl || !contentEl) return;

      gsap.registerPlugin(ScrollTrigger, ScrollSmoother);
      const smoother = ScrollSmoother.create({
        wrapper: wrapperEl,
        content: contentEl,
        smooth: 0.9,
        effects: false,
      });
      teardown = () => smoother.kill();
    })();

    return () => {
      cancelled = true;
      teardown?.();
    };
  }, []);

  return (
    <div ref={wrapper} className={className}>
      <div ref={content}>{children}</div>
    </div>
  );
}
