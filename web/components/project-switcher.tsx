"use client";

import type { ReactNode } from "react";
import { useRef } from "react";
import { usePathname } from "next/navigation";
import { switchProjectAction } from "@/app/actions";
import type { OrgSummary } from "@/lib/types";

export function ProjectSwitcher({
  orgs,
  activeProjectId,
}: {
  orgs: OrgSummary[];
  activeProjectId: string;
}): ReactNode {
  const pathname = usePathname();
  const formRef = useRef<HTMLFormElement>(null);
  const hasProjects = orgs.some((o) => o.projects.length > 0);

  if (!hasProjects) {
    return <span className="muted">No projects</span>;
  }

  return (
    <form ref={formRef} action={switchProjectAction} className="project-switcher">
      <input type="hidden" name="returnTo" value={pathname || "/overview"} />
      <label htmlFor="tw-project-select" className="sr-only">
        Active project
      </label>
      <select
        id="tw-project-select"
        name="projectId"
        defaultValue={activeProjectId}
        key={activeProjectId}
        onChange={() => formRef.current?.requestSubmit()}
        aria-label="Active project"
      >
        {orgs.map((org) => (
          <optgroup key={org.id} label={org.name}>
            {org.projects.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name} ({p.id})
              </option>
            ))}
          </optgroup>
        ))}
      </select>
    </form>
  );
}
