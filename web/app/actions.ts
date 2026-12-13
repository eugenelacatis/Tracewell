"use server";

import { revalidatePath } from "next/cache";
import { cookies } from "next/headers";
import { redirect, unstable_rethrow } from "next/navigation";
import {
  cookieOptions,
  PROJECT_COOKIE,
  PROJECT_MAX_AGE_SECONDS,
  SESSION_COOKIE,
  SESSION_MAX_AGE_SECONDS,
} from "@/lib/cookies";
import { isDemoGuest, isDemoMode } from "@/lib/demo";
import {
  createAlertRule,
  createAPIKey,
  createProject,
  deleteAlertRule,
  fetchMeWithToken,
  loginWithPassword,
  logoutSession,
  patchAlertRule,
  QueryError,
  requireAuth,
  revokeAPIKey,
} from "@/lib/query";
import type { AlertChannel, AlertMetric, CreatedAPIKey } from "@/lib/types";

export interface ActionState {
  error?: string;
  ok?: boolean;
}

export interface APIKeyActionState {
  error?: string;
  createdKey?: CreatedAPIKey;
}

// Visitors share one demo account, so actions that hand out credentials or change the org are off.
const DEMO_LOCKED = "Creating projects and API keys is turned off in the public demo.";
const DEMO_RULES_LOCKED = "Alert rules are read-only in the public demo.";

/** Whether the caller is the shared demo account. Signs in first (or redirects) in demo mode. */
async function isGuestSession(): Promise<boolean> {
  if (!isDemoMode()) return false;
  const auth = await requireAuth();
  return isDemoGuest(auth.me.user.email);
}

function errorMessage(err: unknown): string {
  if (err instanceof QueryError) return err.message;
  return "Request failed. Check that the gateway and query-svc are running.";
}

export async function loginAction(
  _prev: ActionState,
  formData: FormData,
): Promise<ActionState> {
  const email = String(formData.get("email") ?? "").trim();
  const password = String(formData.get("password") ?? "");
  if (!email || !password) {
    return { error: "Enter both email and password." };
  }

  let token: string;
  try {
    const res = await loginWithPassword(email, password);
    token = res.token;
  } catch (err) {
    return { error: errorMessage(err) };
  }

  const store = await cookies();
  store.set(SESSION_COOKIE, token, cookieOptions(SESSION_MAX_AGE_SECONDS));

  try {
    const me = await fetchMeWithToken(token);
    const firstProj = me.orgs.flatMap((o) => o.projects)[0];
    const currentProj = store.get(PROJECT_COOKIE)?.value;
    const validCurrent = me.orgs.some((o) => o.projects.some((p) => p.id === currentProj));
    if (firstProj && !validCurrent) {
      store.set(PROJECT_COOKIE, firstProj.id, cookieOptions(PROJECT_MAX_AGE_SECONDS));
    }
  } catch {
    // Project selection resolves cleanly on the next request.
  }

  redirect("/overview");
}

export async function logoutAction(): Promise<void> {
  // The demo guest has no sign-in form to return to; /demo would sign the visitor straight back in.
  if (await isGuestSession()) redirect("/");
  const store = await cookies();
  const token = store.get(SESSION_COOKIE)?.value;
  if (token) {
    try {
      await logoutSession(token);
    } catch {
      // Clear local cookies even if backend session already expired.
    }
  }
  store.delete(SESSION_COOKIE);
  store.delete(PROJECT_COOKIE);
  redirect("/login");
}

export async function switchProjectAction(formData: FormData): Promise<void> {
  const ctx = await requireAuth();
  const projectId = String(formData.get("projectId") ?? "").trim();
  const returnTo = String(formData.get("returnTo") ?? "/overview").trim();
  if (ctx.allProjects.some((p) => p.id === projectId)) {
    const store = await cookies();
    store.set(PROJECT_COOKIE, projectId, cookieOptions(PROJECT_MAX_AGE_SECONDS));
  }
  revalidatePath("/", "layout");
  const safePath = returnTo.startsWith("/") && !returnTo.startsWith("//") ? returnTo : "/overview";
  redirect(safePath);
}

export async function createProjectAction(
  _prev: ActionState,
  formData: FormData,
): Promise<ActionState> {
  if (await isGuestSession()) return { error: DEMO_LOCKED };
  const orgId = String(formData.get("orgId") ?? "").trim();
  const name = String(formData.get("name") ?? "").trim();
  if (!orgId || !name) {
    return { error: "Organization and project name are required." };
  }
  let createdId: string;
  try {
    const created = await createProject(orgId, name);
    createdId = created.id;
  } catch (err) {
    unstable_rethrow(err);
    return { error: errorMessage(err) };
  }
  const store = await cookies();
  store.set(PROJECT_COOKIE, createdId, cookieOptions(PROJECT_MAX_AGE_SECONDS));
  revalidatePath("/", "layout");
  return { ok: true };
}

export async function saveAlertRuleAction(
  _prev: ActionState,
  formData: FormData,
): Promise<ActionState> {
  if (await isGuestSession()) return { error: DEMO_RULES_LOCKED };
  const id = String(formData.get("id") ?? "").trim();
  const name = String(formData.get("name") ?? "").trim();
  const metric = String(formData.get("metric") ?? "error_rate") as AlertMetric;
  const thresholdRaw = String(formData.get("threshold") ?? "").trim();
  const windowRaw = String(formData.get("windowSeconds") ?? "60").trim();
  const cooldownRaw = String(formData.get("cooldownSeconds") ?? "300").trim();
  const channel = String(formData.get("channel") ?? "log") as AlertChannel;
  const target = channel === "log" ? "" : String(formData.get("target") ?? "").trim();
  const enabled = formData.get("enabled") !== "false";

  const threshold = Number(thresholdRaw);
  const windowSeconds = Number.parseInt(windowRaw, 10);
  const cooldownSeconds = Number.parseInt(cooldownRaw, 10);
  if (thresholdRaw === "" || Number.isNaN(threshold)) {
    return { error: "Threshold must be a number." };
  }
  if (Number.isNaN(windowSeconds) || Number.isNaN(cooldownSeconds)) {
    return { error: "Window and cooldown must be whole seconds." };
  }

  try {
    if (id) {
      await patchAlertRule(id, {
        name,
        metric,
        threshold,
        windowSeconds,
        cooldownSeconds,
        channel,
        target,
        enabled,
      });
    } else {
      await createAlertRule({
        name,
        metric,
        threshold,
        windowSeconds,
        cooldownSeconds,
        channel,
        target,
        enabled,
      });
    }
  } catch (err) {
    unstable_rethrow(err);
    return { error: errorMessage(err) };
  }

  revalidatePath("/alerts");
  return { ok: true };
}

export async function toggleAlertRuleAction(formData: FormData): Promise<void> {
  if (await isGuestSession()) return;
  const id = String(formData.get("id") ?? "").trim();
  const enabled = String(formData.get("enabled") ?? "") === "true";
  if (!id) return;
  try {
    await patchAlertRule(id, { enabled });
  } catch (err) {
    unstable_rethrow(err);
    // Surface state on re-render.
  }
  revalidatePath("/alerts");
}

export async function deleteAlertRuleAction(formData: FormData): Promise<void> {
  if (await isGuestSession()) return;
  const id = String(formData.get("id") ?? "").trim();
  if (!id) return;
  try {
    await deleteAlertRule(id);
  } catch (err) {
    unstable_rethrow(err);
    // Surface state on re-render.
  }
  revalidatePath("/alerts");
}

export async function createAPIKeyAction(
  _prev: APIKeyActionState,
  formData: FormData,
): Promise<APIKeyActionState> {
  if (await isGuestSession()) return { error: DEMO_LOCKED };
  const ctx = await requireAuth();
  if (!ctx.activeProject) {
    return { error: "Select or create a project first." };
  }
  const name = String(formData.get("name") ?? "").trim();
  if (!name) {
    return { error: "Key name is required." };
  }
  try {
    const createdKey = await createAPIKey(ctx.activeProject.id, name);
    revalidatePath("/settings/api-keys");
    return { createdKey };
  } catch (err) {
    unstable_rethrow(err);
    return { error: errorMessage(err) };
  }
}

export async function revokeAPIKeyAction(formData: FormData): Promise<void> {
  if (await isGuestSession()) return;
  const ctx = await requireAuth();
  const id = String(formData.get("id") ?? "").trim();
  if (!ctx.activeProject || !id) return;
  try {
    await revokeAPIKey(ctx.activeProject.id, id);
  } catch (err) {
    unstable_rethrow(err);
    // Surface state on re-render.
  }
  revalidatePath("/settings/api-keys");
}
