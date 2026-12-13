import type { ReactNode } from "react";
import Link from "next/link";
import { logoutAction } from "@/app/actions";
import { grafanaUrl, isDemoGuest } from "@/lib/demo";
import type { AuthContext } from "@/lib/query";
import { ProjectSwitcher } from "./project-switcher";

export type NavSection = "overview" | "traces" | "sessions" | "alerts" | "integrity" | "api-keys";

const NAV_ITEMS: Array<{ key: NavSection; href: string; label: string }> = [
  { key: "overview", href: "/overview", label: "Overview" },
  { key: "traces", href: "/traces", label: "Traces" },
  { key: "sessions", href: "/sessions", label: "Sessions" },
  { key: "alerts", href: "/alerts", label: "Alerts" },
  { key: "integrity", href: "/integrity", label: "Integrity" },
  { key: "api-keys", href: "/settings/api-keys", label: "API Keys" },
];

export function AppShell({
  auth,
  active,
  children,
}: {
  auth: AuthContext;
  active: NavSection;
  children: ReactNode;
}): ReactNode {
  const demo = isDemoGuest(auth.me.user.email);
  const grafana = grafanaUrl();
  const navItems = demo ? NAV_ITEMS.filter((item) => item.key !== "api-keys") : NAV_ITEMS;
  return (
    <>
      <header className="topbar">
        <div className="topbar-left">
          <Link href="/overview" className="brand">
            <span className="brand-dot" aria-hidden="true" />
            Tracewell
          </Link>
          <nav className="topnav" aria-label="Primary">
            {navItems.map((item) => (
              <Link
                key={item.key}
                href={item.href}
                className={item.key === active ? "active" : undefined}
                aria-current={item.key === active ? "page" : undefined}
              >
                {item.label}
              </Link>
            ))}
            {grafana && (
              <a href={grafana} target="_blank" rel="noreferrer">
                Platform health ↗
              </a>
            )}
          </nav>
        </div>
        <div className="topbar-right">
          <ProjectSwitcher
            orgs={auth.me.orgs}
            activeProjectId={auth.activeProject?.id ?? ""}
          />
          {demo ? (
            <span className="user-chip" title="Everyone shares this read-mostly demo account">
              Public demo
            </span>
          ) : (
            <>
              <span className="user-chip" title={auth.me.user.email}>
                {auth.me.user.name}
              </span>
              <form action={logoutAction}>
                <button type="submit" className="btn btn-ghost">
                  Sign out
                </button>
              </form>
            </>
          )}
        </div>
      </header>
      <main>{children}</main>
    </>
  );
}
