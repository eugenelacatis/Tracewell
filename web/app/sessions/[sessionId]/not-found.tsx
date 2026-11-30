import type { ReactNode } from "react";
import Link from "next/link";
import { AppShell } from "@/components/shell";
import { resolveOptionalAuth } from "@/lib/query";

export default async function SessionNotFound(): Promise<ReactNode> {
  const auth = await resolveOptionalAuth().catch(() => null);
  const content = (
    <div className="card state stack-sm">
      <h2>Session not found</h2>
      <p className="muted">No trace in this project carries that sessionId.</p>
      <div>
        <Link href="/sessions" className="btn btn-sm">
          Back to sessions
        </Link>
      </div>
    </div>
  );

  if (!auth) {
    return <main>{content}</main>;
  }
  return (
    <AppShell auth={auth} active="sessions">
      {content}
    </AppShell>
  );
}
