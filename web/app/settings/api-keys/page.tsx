import type { ReactNode } from "react";
import { unstable_rethrow } from "next/navigation";
import { APIKeysManager } from "@/components/api-keys-manager";
import { AppShell } from "@/components/shell";
import { ErrorState } from "@/components/states";
import { isDemoGuest } from "@/lib/demo";
import { listAPIKeys, requireAuth } from "@/lib/query";
import type { APIKeyItem } from "@/lib/types";

export default async function APIKeysPage(): Promise<ReactNode> {
  const auth = await requireAuth();
  if (isDemoGuest(auth.me.user.email)) {
    return (
      <AppShell auth={auth} active="api-keys">
        <div className="page-head">
          <div>
            <h1>API Keys &amp; Projects</h1>
            <p className="muted">
              API keys and project settings are turned off in the public demo, because every visitor
              shares one account. Run Tracewell locally with docker compose to manage keys.
            </p>
          </div>
        </div>
      </AppShell>
    );
  }
  const ownerOrgs = auth.me.orgs.filter((o) => o.role === "owner");

  let keys: APIKeyItem[] = [];
  let loadError: unknown = null;
  if (auth.activeProject) {
    try {
      const res = await listAPIKeys(auth.activeProject.id);
      keys = res.apiKeys;
    } catch (err) {
      unstable_rethrow(err);
      loadError = err;
    }
  }

  return (
    <AppShell auth={auth} active="api-keys">
      <div className="page-head">
        <div>
          <h1>API Keys &amp; Projects</h1>
          <p className="muted">
            Manage ingest and read API keys for {auth.activeProject?.name ?? "your organization"}
          </p>
        </div>
      </div>

      {loadError ? (
        <ErrorState error={loadError} />
      ) : (
        <APIKeysManager
          keys={keys}
          ownerOrgs={ownerOrgs}
          projectName={auth.activeProject?.name ?? "project"}
        />
      )}
    </AppShell>
  );
}
