"use client";

import { useState, useEffect, useRef, type MouseEvent } from "react";
import Link from "next/link";
import { motion, AnimatePresence, useScroll, useTransform } from "framer-motion";
import { BrandMark } from "@/components/ui/brand-mark";
import { MagneticCta } from "@/components/ui/magnetic-cta";
import { NAV_LINKS, PRIMARY_CTA } from "@/lib/data/site";

export function Navbar() {
  const { scrollY } = useScroll();
  const bgOpacity = useTransform(scrollY, [0, 80], [0, 0.85]);
  const borderOpacity = useTransform(scrollY, [0, 80], [0, 0.08]);

  // The header fades in a background as the page scrolls under it. Composed
  // with color-mix against the theme tokens rather than interpolating a literal
  // rgba(250,250,249) — which was the page's light background hardcoded into a
  // component, and stayed stubbornly cream once the page could be dark.
  const headerBg = useTransform(bgOpacity, (v) => `color-mix(in srgb, var(--bg) ${v * 100}%, transparent)`);
  const headerBorder = useTransform(
    borderOpacity,
    (v) => `color-mix(in srgb, var(--fg) ${v * 100}%, transparent)`,
  );

  const [open, setOpen] = useState(false);
  const toggleRef = useRef<HTMLButtonElement>(null);
  const menuRef = useRef<HTMLDivElement>(null);

  function onMobileLinkClick(event: MouseEvent<HTMLAnchorElement>) {
    if (event.defaultPrevented || event.button !== 0 || event.altKey ||
        event.ctrlKey || event.metaKey || event.shiftKey) return;
    // Give focus a safe fallback. The document anchor handler moves it to
    // the destination when this link points to a section on the page.
    toggleRef.current?.focus({ preventScroll: true });
    setOpen(false);
  }

  useEffect(() => {
    if (!open) return;
    const prev = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    menuRef.current?.querySelector<HTMLAnchorElement>("a[href]")?.focus({ preventScroll: true });
    function onEscape(event: KeyboardEvent) {
      if (event.key !== "Escape" || event.defaultPrevented) return;
      event.preventDefault();
      setOpen(false);
      toggleRef.current?.focus({ preventScroll: true });
    }
    document.addEventListener("keydown", onEscape);
    return () => {
      document.removeEventListener("keydown", onEscape);
      document.body.style.overflow = prev;
    };
  }, [open]);

  useEffect(() => {
    // 1024px is Tailwind's lg, where the toggle and the menu both disappear.
    // Watching a wider breakpoint left a band of widths in which an open menu
    // vanished with the page still scroll-locked and nothing left to close it.
    const mq = window.matchMedia("(min-width: 1024px)");
    const onChange = (e: MediaQueryListEvent) => {
      if (e.matches) setOpen(false);
    };
    mq.addEventListener("change", onChange);
    return () => mq.removeEventListener("change", onChange);
  }, []);

  return (
    <motion.header
      className="sticky inset-x-0 top-0 z-50 px-4 backdrop-blur-md sm:px-[72px]"
      style={{
        backgroundColor: headerBg,
        borderBottom: "1px solid",
        borderColor: headerBorder,
      }}
    >
      <div className="mx-auto flex max-w-[1400px] items-center justify-between px-6 py-5">
        <Link href="/" aria-label="stelfin - home">
          <BrandMark />
        </Link>

        <nav aria-label="Primary" className="hidden lg:block">
          <ul className="flex items-center gap-10 text-base font-medium text-fg-muted">
            {NAV_LINKS.map((link) => (
              <li key={link.href}>
                <a href={link.href} className="group relative transition-colors hover:text-fg">
                  {link.label}
                  <span className="absolute -bottom-1 left-0 h-px w-full origin-left scale-x-0 bg-fg transition-transform duration-300 ease-[cubic-bezier(0.16,1,0.3,1)] group-hover:scale-x-100" />
                </a>
              </li>
            ))}
          </ul>
        </nav>

        <div className="hidden lg:block">
          <MagneticCta href={PRIMARY_CTA.href} target="_blank" rel="noopener" className="text-base">
            {PRIMARY_CTA.label}
          </MagneticCta>
        </div>

        <button
          type="button"
          ref={toggleRef}
          aria-label={open ? "Close menu" : "Open menu"}
          aria-expanded={open}
          aria-controls="mobile-nav"
          onClick={() => setOpen((v) => !v)}
          className="relative grid h-10 w-10 place-items-center rounded-control text-fg transition-colors hover:bg-fg/5 lg:hidden"
        >
          <span className="sr-only">Menu</span>
          <span aria-hidden="true" className="relative block h-4 w-5">
            <span className={`absolute left-0 right-0 top-0 h-[2px] rounded-full bg-current transition-transform duration-200 ${open ? "translate-y-[7px] rotate-45" : ""}`} />
            <span className={`absolute left-0 right-0 top-1/2 h-[2px] -translate-y-1/2 rounded-full bg-current transition-opacity duration-200 ${open ? "opacity-0" : "opacity-100"}`} />
            <span className={`absolute left-0 right-0 bottom-0 h-[2px] rounded-full bg-current transition-transform duration-200 ${open ? "-translate-y-[7px] -rotate-45" : ""}`} />
          </span>
        </button>
      </div>

      <AnimatePresence>
        {open && (
          <motion.div
            id="mobile-nav"
            ref={menuRef}
            initial={{ opacity: 0, y: -8 }}
            animate={{ opacity: 1, y: 0 }}
            exit={{ opacity: 0, y: -8 }}
            transition={{ duration: 0.18, ease: "easeOut" }}
            className="overscroll-contain lg:hidden"
          >
            <nav aria-label="Mobile" className="border-t border-line bg-bg/95 backdrop-blur-md">
              <ul className="flex flex-col gap-1 px-6 py-4 text-base font-semibold text-fg-muted">
                {NAV_LINKS.map((link) => (
                  <li key={link.href}>
                    <a href={link.href} onClick={onMobileLinkClick} className="block rounded-control py-3 transition-colors hover:text-fg">
                      {link.label}
                    </a>
                  </li>
                ))}
                <li className="pt-3">
                  <MagneticCta href={PRIMARY_CTA.href} target="_blank" rel="noopener">
                    {PRIMARY_CTA.label}
                  </MagneticCta>
                </li>
              </ul>
            </nav>
          </motion.div>
        )}
      </AnimatePresence>
    </motion.header>
  );
}
