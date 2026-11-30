"use client";

import type { ReactNode } from "react";
import { useActionState } from "react";
import { type ActionState, loginAction } from "@/app/actions";

const initialState: ActionState = {};

export function LoginForm(): ReactNode {
  const [state, action, pending] = useActionState(loginAction, initialState);

  return (
    <form action={action} className="stack-md">
      {state.error && (
        <div className="banner error" role="alert">
          {state.error}
        </div>
      )}
      <div className="field">
        <label htmlFor="login-email">Email</label>
        <input
          id="login-email"
          name="email"
          type="email"
          autoComplete="email"
          required
          defaultValue="dev@tracewell.local"
        />
      </div>
      <div className="field">
        <label htmlFor="login-password">Password</label>
        <input
          id="login-password"
          name="password"
          type="password"
          autoComplete="current-password"
          required
        />
      </div>
      <button type="submit" className="btn btn-primary btn-block" disabled={pending}>
        {pending ? "Signing in..." : "Sign in"}
      </button>
    </form>
  );
}
