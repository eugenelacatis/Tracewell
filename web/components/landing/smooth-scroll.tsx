"use client";

import type { ReactNode } from "react";
import { useEffect, useRef } from "react";

interface SmoothScrollProps {
  className?: string;
  children: ReactNode;
}

/**
 * Inertial scrolling and scroll-in reveals for the landing page only.
 *
 * GSAP is imported dynamically after hydration, so it never sits in the dashboard's bundle and never
 * blocks the landing page's first paint. It is skipped entirely for reduced motion. Smoothing runs
 * only for a fine pointer (mouse or trackpad); touch devices keep native scrolling.
 * Elements marked `data-reveal` fade up as they enter. Anything already on screen when the script
 * loads is left alone, so nothing visible blinks out and back in.
 */
export function SmoothScroll({ className, children }: SmoothScrollProps): ReactNode {
  const wrapper = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (window.matchMedia("(prefers-reduced-motion: reduce)").matches) return;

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
      const smooth = window.matchMedia("(pointer: fine)").matches;

      const ctx = gsap.context(() => {
        if (smooth) {
          ScrollSmoother.create({
            wrapper: wrapperEl,
            content: contentEl,
            smooth: 0.9,
            effects: false,
            smoothTouch: false,
          });
        }

        const fold = window.innerHeight * 0.92;
        for (const el of gsap.utils.toArray<HTMLElement>("[data-reveal]", contentEl)) {
          const top = el.getBoundingClientRect().top;
          if (top < fold) continue;
          gsap.from(el, {
            autoAlpha: 0,
            y: 28,
            duration: 0.9,
            ease: "power3.out",
            scrollTrigger: { trigger: el, start: "top 90%", once: true },
          });
        }
      }, contentEl);

      teardown = () => {
        ScrollSmoother.get()?.kill();
        ctx.revert();
      };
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
