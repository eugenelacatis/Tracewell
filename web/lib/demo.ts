// Public demo mode: visitors reach the dashboard without a login form.
// WEB_DEMO_MODE=true makes /demo sign the visitor in, on the server, as the seeded demo user.
// The credentials stay on the server; the browser only ever gets the httpOnly session cookie.
import "server-only";

export const REPO_URL = "https://github.com/eugenelacatis/cmpe273group4";

export function isDemoMode(): boolean {
  return process.env.WEB_DEMO_MODE === "true";
}

export function demoCredentials(): { email: string; password: string } | null {
  const email = process.env.WEB_DEMO_EMAIL?.trim();
  const password = process.env.WEB_DEMO_PASSWORD;
  if (!email || !password) return null;
  return { email, password };
}

/** Optional link to the recorded demo. Buttons that need it are hidden when it is unset. */
export function demoVideoUrl(): string | null {
  const url = process.env.WEB_DEMO_VIDEO_URL?.trim();
  return url ? url : null;
}

/**
 * Whether this signed-in user is the shared public demo account. Only that account is restricted:
 * anyone else who signs in (a real customer's admin) keeps full access while demo mode is on.
 * With demo mode on but no demo email configured, everyone is restricted, so it fails closed.
 */
export function isDemoGuest(email: string): boolean {
  if (!isDemoMode()) return false;
  const guest = demoCredentials()?.email.toLowerCase();
  return !guest || email.toLowerCase() === guest;
}

/** Public Grafana dashboard for the platform itself. The nav link is hidden when this is unset. */
export function grafanaUrl(): string | null {
  const url = process.env.WEB_GRAFANA_URL?.trim();
  return url ? url : null;
}

/** Where the dashboard's sign-in step sends people: /demo in demo mode, otherwise /login. */
export function signInPath(): "/demo" | "/login" {
  return isDemoMode() ? "/demo" : "/login";
}

const READY_TTL_MS = 10_000;
const READY_TIMEOUT_MS = 1_000;
let readyCache: { at: number; ok: boolean } | null = null;

/**
 * Whether the dashboard can serve data right now: the gateway and query-svc both answer.
 * An unauthenticated GET /v1/me returns 401 when query-svc is up; a network error or 5xx
 * (Envoy answers 503 with no healthy upstream) means a dashboard button would lead nowhere.
 * Cached for 10 s across requests so the landing page doesn't probe on every view.
 */
export async function isDashboardReady(): Promise<boolean> {
  const now = Date.now();
  if (readyCache && now - readyCache.at < READY_TTL_MS) {
    return readyCache.ok;
  }
  const base = (process.env.WEB_QUERY_URL ?? "http://localhost:8080").replace(/\/+$/, "");
  let ok = false;
  try {
    const res = await fetch(`${base}/v1/me`, {
      cache: "no-store",
      signal: AbortSignal.timeout(READY_TIMEOUT_MS),
    });
    ok = res.status < 500;
  } catch {
    ok = false;
  }
  readyCache = { at: now, ok };
  return ok;
}
