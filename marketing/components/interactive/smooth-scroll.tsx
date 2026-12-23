"use client";

import { useEffect, type ReactNode } from "react";
import Lenis from "lenis";

interface SmoothScrollProps {
  children: ReactNode;
}

const REDUCED_MOTION_QUERY = "(prefers-reduced-motion: reduce)";

/**
 * Resolves an in-page `href` such as `#security` to its target element.
 * Looks the id up directly instead of treating the href as a CSS selector,
 * so a bare `#`, an empty fragment or an id that is not a valid selector
 * (`#1st`, `#a:b`) returns null instead of throwing.
 */
function findAnchorTarget(href: string): HTMLElement | null {
  if (!href.startsWith("#") || href.length < 2) return null;
  let id: string;
  try {
    id = decodeURIComponent(href.slice(1));
  } catch {
    return null;
  }
  return document.getElementById(id);
}

/**
 * Moves keyboard focus to the section an anchor jumped to, so the next Tab
 * continues inside it instead of going back to the link in the header.
 */
function focusSection(el: HTMLElement) {
  if (!el.hasAttribute("tabindex")) el.setAttribute("tabindex", "-1");
  el.focus({ preventScroll: true });
}

/**
 * SmoothScroll
 *
 * Wraps the page in Lenis for momentum-based smooth scrolling, and routes
 * anchor-link clicks through it so in-page jumps animate instead of
 * snapping.
 *
 * Visitors who ask for reduced motion get no Lenis at all: the page scrolls
 * natively and anchor links jump without animation (`scroll-margin-top` in
 * globals.css keeps the heading clear of the sticky header). The setting is
 * followed live, so turning it on or off applies without a reload.
 */
export function SmoothScroll({ children }: SmoothScrollProps) {
  useEffect(() => {
    const reducedMotion = window.matchMedia(REDUCED_MOTION_QUERY);
    let lenis: Lenis | null = null;
    let frame = 0;

    function start() {
      const instance = new Lenis({
        duration: 1.2,
        easing: (t: number) => Math.min(1, 1.001 - Math.pow(2, -10 * t)),
        smoothWheel: true,
        touchMultiplier: 1.5,
      });
      lenis = instance;

      function raf(time: number) {
        instance.raf(time);
        frame = requestAnimationFrame(raf);
      }
      frame = requestAnimationFrame(raf);
    }

    function stop() {
      cancelAnimationFrame(frame);
      lenis?.destroy();
      lenis = null;
    }

    function sync() {
      if (reducedMotion.matches) stop();
      else if (!lenis) start();
    }
    sync();

    function handleAnchor(e: MouseEvent) {
      const target = e.target as HTMLElement;
      const anchor = target.closest("a");
      if (!anchor) return;
      const href = anchor.getAttribute("href");
      if (!href) return;
      const el = findAnchorTarget(href);
      if (!el) return;
      if (lenis) {
        e.preventDefault();
        lenis.scrollTo(el, { offset: -80 });
      }
      // Without Lenis the browser performs the jump itself, instantly.
      focusSection(el);
    }

    reducedMotion.addEventListener("change", sync);
    document.addEventListener("click", handleAnchor);

    return () => {
      reducedMotion.removeEventListener("change", sync);
      document.removeEventListener("click", handleAnchor);
      stop();
    };
  }, []);

  return <>{children}</>;
}
