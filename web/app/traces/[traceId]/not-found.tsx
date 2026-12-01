import type { ReactNode } from "react";
import Link from "next/link";
import { AppShell } from "@/components/shell";
import { resolveOptionalAuth } from "@/lib/query";

export default async function TraceNotFound(): Promise<ReactNode> {
  const auth = await resolveOptionalAuth().catch(() => null);
  const content = (
    <div className="card state stack-sm">
      <h2>Trace not found</h2>
      <p className="muted">
        This trace has not been stored yet, or it belongs to a different project.
      </p>
      <div>
        <Link href="/traces" className="btn btn-sm">
          Back to traces
        </Link>
      </div>
    </div>
  );

  if (!auth) {
    return <main>{content}</main>;
  }
  return (
    <AppShell auth={auth} active="traces">
      {content}
    </AppShell>
  );
}
