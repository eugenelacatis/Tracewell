"use client";

import type { ReactNode } from "react";
import { useActionState, useState } from "react";
import {
  type ActionState,
  type APIKeyActionState,
  createAPIKeyAction,
  createProjectAction,
  revokeAPIKeyAction,
} from "@/app/actions";
import { formatTime } from "@/lib/format";
import type { APIKeyItem, OrgSummary } from "@/lib/types";

const initialKeyState: APIKeyActionState = {};
const initialProjState: ActionState = {};

export function APIKeysManager({
  keys,
  ownerOrgs,
  projectName,
}: {
  keys: APIKeyItem[];
  ownerOrgs: OrgSummary[];
  projectName: string;
}): ReactNode {
  const [keyState, keyAction, keyPending] = useActionState(
    createAPIKeyAction,
    initialKeyState,
  );
  const [projState, projAction, projPending] = useActionState(
    createProjectAction,
    initialProjState,
  );
  const [copied, setCopied] = useState(false);

  async function copyKey(val: string): Promise<void> {
    try {
      await navigator.clipboard.writeText(val);
      setCopied(true);
      setTimeout(() => setCopied(false), 2000);
    } catch {
      // Clipboard blocked on insecure origin; user can copy text directly.
    }
  }

  return (
    <div className="stack-lg">
      <section className="card panel stack-md">
        <div>
          <h2>Mint API key for {projectName}</h2>
          <p className="muted">
            Only the SHA-256 hash is stored in Postgres. Copy the secret immediately after creation.
          </p>
        </div>

        {keyState.error && (
          <div className="banner error" role="alert">
            {keyState.error}
          </div>
        )}

        {keyState.createdKey && (
          <div className="banner ok stack-sm" role="status">
            <div>
              <strong>Save this key now.</strong> It will not be shown again:
            </div>
            <div className="secret-row">
              <code className="mono secret-code">{keyState.createdKey.key}</code>
              <button
                type="button"
                className="btn btn-sm"
                onClick={() => copyKey(keyState.createdKey!.key)}
              >
                {copied ? "Copied" : "Copy"}
              </button>
            </div>
          </div>
        )}

        <form action={keyAction} className="inline-create">
          <div className="field grow">
            <label htmlFor="new-key-name" className="sr-only">
              Key name
            </label>
            <input
              id="new-key-name"
              name="name"
              type="text"
              required
              placeholder="Key label, e.g. production-backend"
            />
          </div>
          <button type="submit" className="btn btn-primary" disabled={keyPending}>
            {keyPending ? "Creating..." : "Create API key"}
          </button>
        </form>
      </section>

      <section className="stack-sm">
        <h2>Project keys</h2>
        {keys.length === 0 ? (
          <div className="card state">
            <p className="muted">No API keys created for this project yet.</p>
          </div>
        ) : (
          <div className="card table-wrap">
            <table>
              <thead>
                <tr>
                  <th>Name</th>
                  <th>Prefix</th>
                  <th>Created</th>
                  <th>Status</th>
                  <th className="num">Action</th>
                </tr>
              </thead>
              <tbody>
                {keys.map((k) => (
                  <tr key={k.id}>
                    <td>{k.name}</td>
                    <td className="mono">{k.keyPrefix}...</td>
                    <td>{formatTime(k.createdAt)}</td>
                    <td>
                      {k.revokedAt ? (
                        <span className="badge error">Revoked</span>
                      ) : (
                        <span className="badge ok">Active</span>
                      )}
                    </td>
                    <td className="num">
                      {k.revokedAt ? (
                        <span className="muted">{formatTime(k.revokedAt)}</span>
                      ) : (
                        <form action={revokeAPIKeyAction}>
                          <input type="hidden" name="id" value={k.id} />
                          <button type="submit" className="btn btn-sm btn-danger">
                            Revoke
                          </button>
                        </form>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      {ownerOrgs.length > 0 && (
        <section className="card panel stack-md">
          <div>
            <h2>Create project</h2>
            <p className="muted">Add an isolated project workspace inside your organization.</p>
          </div>
          {projState.error && (
            <div className="banner error" role="alert">
              {projState.error}
            </div>
          )}
          {projState.ok && (
            <div className="banner ok" role="status">
              Project created and selected in the header switcher.
            </div>
          )}
          <form action={projAction} className="inline-create">
            <div className="field">
              <label htmlFor="new-proj-org" className="sr-only">
                Organization
              </label>
              <select id="new-proj-org" name="orgId" defaultValue={ownerOrgs[0].id}>
                {ownerOrgs.map((o) => (
                  <option key={o.id} value={o.id}>
                    {o.name}
                  </option>
                ))}
              </select>
            </div>
            <div className="field grow">
              <label htmlFor="new-proj-name" className="sr-only">
                Project name
              </label>
              <input
                id="new-proj-name"
                name="name"
                type="text"
                required
                placeholder="New project name, e.g. staging-assistant"
              />
            </div>
            <button type="submit" className="btn btn-primary" disabled={projPending}>
              {projPending ? "Creating..." : "Create project"}
            </button>
          </form>
        </section>
      )}
    </div>
  );
}
