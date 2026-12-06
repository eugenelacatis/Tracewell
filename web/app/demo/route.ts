// GET /demo: signs the visitor in as the seeded demo user and opens the dashboard.
// Only active when WEB_DEMO_MODE=true. On any failure it sends the visitor back to the landing
// page with ?demo=unavailable, which swaps the dashboard button for links that still work.
import { cookies } from "next/headers";
import { redirect } from "next/navigation";
import {
  cookieOptions,
  PROJECT_COOKIE,
  PROJECT_MAX_AGE_SECONDS,
  SESSION_COOKIE,
  SESSION_MAX_AGE_SECONDS,
} from "@/lib/cookies";
import { demoCredentials, isDemoMode } from "@/lib/demo";
import { fetchMeWithToken, loginWithPassword } from "@/lib/query";

export async function GET(): Promise<Response> {
  if (!isDemoMode()) {
    return new Response("Not found", { status: 404 });
  }

  const creds = demoCredentials();
  if (!creds) {
    console.error("WEB_DEMO_MODE is on but WEB_DEMO_EMAIL or WEB_DEMO_PASSWORD is unset");
    redirect("/?demo=unavailable");
  }

  let token: string;
  let projectId: string | undefined;
  try {
    token = (await loginWithPassword(creds.email, creds.password)).token;
    // Checking the new session here also stops a redirect loop if it can't be read back.
    const me = await fetchMeWithToken(token);
    projectId = me.orgs.flatMap((o) => o.projects)[0]?.id;
  } catch (err) {
    console.error("demo sign-in failed", err);
    redirect("/?demo=unavailable");
  }

  const store = await cookies();
  store.set(SESSION_COOKIE, token, cookieOptions(SESSION_MAX_AGE_SECONDS));
  if (projectId) {
    store.set(PROJECT_COOKIE, projectId, cookieOptions(PROJECT_MAX_AGE_SECONDS));
  }
  redirect("/overview");
}
