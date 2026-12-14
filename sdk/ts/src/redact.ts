// Mask sensitive values before a trace leaves the process. Same rules as sdk/python's redact.py:
// pattern matching for emails, US phone numbers, US SSNs and Luhn-valid card numbers. It doesn't
// catch names, addresses, other secrets or values written in unusual ways.

export type Found = Map<string, number>;

// Not preceded by a letter or digit, so IDs like toolu_4155550142 are left alone. A literal \n, \r or
// \t before a number (JSON nested inside a string) still counts as a boundary.
const START = String.raw`(?:(?<![A-Za-z0-9_])|(?<=\\[nrt]))`;
const END = String.raw`(?![A-Za-z0-9_])`;

const EMAIL = /(?<![A-Za-z0-9._%+-])[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}/g;
const CARD = new RegExp(START + String.raw`\d(?:[ -]?\d){12,18}` + END, "g");
const SSN = new RegExp(START + String.raw`(?!000|666|9\d\d)\d{3}[- ](?!00)\d\d[- ](?!0000)\d{4}` + END, "g");
const PHONE = new RegExp(
  String.raw`(?:(?<![A-Za-z0-9_+])|(?<=\\[nrt]))(?:\+?1[-. ]?)?(?:\([2-9]\d\d\)|[2-9]\d\d)[-. ]?\d{3}[-. ]?\d{4}` + END,
  "g",
);

function luhn(digits: string): boolean {
  let total = 0;
  for (let i = 0; i < digits.length; i++) {
    const n = Number(digits[digits.length - 1 - i]) * (i % 2 ? 2 : 1);
    total += n > 9 ? n - 9 : n;
  }
  return total % 10 === 0;
}

function count(found: Found, kind: string): void {
  found.set(kind, (found.get(kind) ?? 0) + 1);
}

/** text with sensitive values masked, adding what was masked to found. */
export function redactText(text: string, found: Found): string {
  const placeholder = (kind: string) => () => {
    count(found, kind);
    return `[redacted ${kind}]`;
  };
  const emails = text.includes("@") ? text.replace(EMAIL, placeholder("email")) : text;
  return emails
    .replace(CARD, (match) => {
      const digits = match.replace(/[ -]/g, "");
      if (!luhn(digits)) return match;
      count(found, "credit_card");
      return `**** ${digits.slice(-4)}`;
    })
    .replace(SSN, placeholder("ssn"))
    .replace(PHONE, placeholder("phone"));
}

/** redactText applied to every string in a parsed JSON value. Object keys are left as they are. */
export function redactValue(value: unknown, found: Found): unknown {
  if (typeof value === "string") return redactText(value, found);
  if (Array.isArray(value)) return value.map((v) => redactValue(v, found));
  if (typeof value === "object" && value !== null) {
    return Object.fromEntries(Object.entries(value).map(([k, v]) => [k, redactValue(v, found)]));
  }
  return value;
}

/** A JSON prompt is redacted string by string, so it stays valid JSON. */
export function redactPrompt(prompt: string, found: Found): string {
  let decoded: unknown;
  try {
    decoded = JSON.parse(prompt);
  } catch {
    return redactText(prompt, found);
  }
  if (typeof decoded !== "object" || decoded === null) return redactText(prompt, found);
  const mine: Found = new Map();
  const redacted = redactValue(decoded, mine);
  if (mine.size === 0) return prompt;
  for (const [kind, n] of mine) found.set(kind, (found.get(kind) ?? 0) + n);
  return JSON.stringify(redacted);
}
