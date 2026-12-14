import { describe, expect, it } from "vitest";

import { Tracewell } from "../src/client.js";
import { redactText } from "../src/redact.js";

const RAW = ["4000 5073 8576 2923", "4000507385762923", "555-0124", "maya@lumenlabs.example", "123-45-6789"];

async function send(redact?: boolean): Promise<string> {
  let body = "";
  const tw = new Tracewell({
    redact,
    transport: async (b) => {
      body += b.toString();
      return { status: 202 };
    },
  });
  expect(() =>
    tw.trace("chat", () => {
      tw.span("tool", { kind: "tool", metadata: { input: { email: "maya@lumenlabs.example" } } }, () => {});
      tw.generation("llm", { provider: "anthropic", model: "m", prompt: [{ content: "ssn 123-45-6789" }] }, (gen) => {
        gen.setOutput("Card 4000 5073 8576 2923, phone (206) 555-0124");
      });
      tw.span("fail", () => {
        throw new Error("bad card 4000507385762923");
      });
    }),
  ).toThrow();
  await tw.flush();
  return body;
}

describe("redaction", () => {
  it("masks values and leaves other text alone", () => {
    expect(redactText("card 4000-5073-8576-2923, call +1 206-555-0124", new Map())).toBe(
      "card **** 2923, call [redacted phone]",
    );
    for (const text of ["txn_9134", "4000 5073 8576 2924", "toolu_012065550124", "1765432100"]) {
      expect(redactText(text, new Map())).toBe(text);
    }
  });

  it("sends nothing sensitive by default", async () => {
    const body = await send();
    expect(RAW.filter((v) => body.includes(v))).toEqual([]);
    expect(body).toContain('"redacted_completion":"credit_card=1,phone=1"');
  });

  it("can be turned off", async () => {
    expect(await send(false)).toContain("4000 5073 8576 2923");
  });
});
