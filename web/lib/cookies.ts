import "server-only";

export const SESSION_COOKIE = "tw_session";
export const PROJECT_COOKIE = "tw_project";
export const SESSION_MAX_AGE_SECONDS = 7 * 24 * 60 * 60;
export const PROJECT_MAX_AGE_SECONDS = 30 * 24 * 60 * 60;

export function cookieOptions(maxAge: number): {
  httpOnly: true;
  sameSite: "lax";
  path: string;
  maxAge: number;
  secure: boolean;
} {
  return {
    httpOnly: true,
    sameSite: "lax",
    path: "/",
    maxAge,
    // Keep httpOnly cookies working over plaintext http:// on compose, kind and AWS NLB unless TLS is configured.
    secure: process.env.WEB_COOKIE_SECURE === "true",
  };
}
