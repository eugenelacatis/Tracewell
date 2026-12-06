import type { ReactNode } from "react";
import { redirect } from "next/navigation";
import { LoginForm } from "@/components/login-form";
import { resolveOptionalAuth } from "@/lib/query";

export default async function LoginPage(): Promise<ReactNode> {
  let existing = null;
  try {
    existing = await resolveOptionalAuth();
  } catch {
    // Render login page even if gateway is starting up; submitting shows a clear error.
  }
  if (existing) {
    redirect("/overview");
  }

  return (
    <div className="auth-wrap">
      <div className="card auth-card stack-md">
        <div className="stack-sm">
          <div className="brand">
            <span className="brand-dot" aria-hidden="true" />
            Tracewell
          </div>
          <h1>Sign in to your workspace</h1>
          <p className="muted">
            Inspect traces, session timelines, evaluator scores and alert rules across your projects.
          </p>
        </div>
        <LoginForm />
        <p className="muted">
          Local dev seed: <code className="mono">dev@tracewell.local</code> with password{" "}
          <code className="mono">tracewell</code>
        </p>
      </div>
    </div>
  );
}
