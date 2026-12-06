// Public landing page. Needs no session; the dashboard itself lives under /overview.
// Every button is checked before it renders: the dashboard button only appears when the gateway
// and query-svc answer, otherwise the page offers the recorded demo or the source code instead.
import type { Metadata, Viewport } from "next";
import type { CSSProperties, ReactNode } from "react";
import { Geist, Geist_Mono } from "next/font/google";
import { CopyButton } from "@/components/landing/copy-button";
import { LimitLanes, WindowBars } from "@/components/landing/diagrams";
import { SequenceRibbon } from "@/components/landing/sequence-ribbon";
import { SmoothScroll } from "@/components/landing/smooth-scroll";
import { demoVideoUrl, isDashboardReady, isDemoMode, REPO_URL } from "@/lib/demo";
import styles from "./landing.module.css";

// The landing page sets its own type; the dashboard keeps IBM Plex from the root layout.
const geist = Geist({ subsets: ["latin"], variable: "--font-geist", display: "swap" });
const geistMono = Geist_Mono({ subsets: ["latin"], variable: "--font-geist-mono", display: "swap" });

export const metadata: Metadata = {
  title: "Tracewell: LLM tracing that shows the batches you lost",
  description:
    "Self-hosted LLM observability. Tracewell numbers every batch your SDK sends and shows the gaps, so your cost and trace totals hold up.",
};

// Matches the page background so mobile browser chrome blends in, and asks for dark form and
// scrollbar rendering. Applies to this route only; the dashboard keeps its own.
export const viewport: Viewport = {
  themeColor: "#000000",
  colorScheme: "dark",
};

const REPORT_URL = `${REPO_URL}/blob/main/docs/REPORT.md`;

// The SDK example from sdk/python/README.md, split into tokens so the <pre> keeps exact spacing.
// t = plain text, k = keyword, s = string, n = number, c = comment.
type TokenKind = "t" | "k" | "s" | "n" | "c";
const SNIPPET: Array<Array<[TokenKind, string]>> = [
  [["k", "from"], ["t", " tracewell "], ["k", "import"], ["t", " Tracewell"]],
  [],
  [["t", "tw = Tracewell()  "], ["c", "# one per process"]],
  [],
  [["k", "with"], ["t", " tw.trace("], ["s", '"chat turn"'], ["t", ", session_id="], ["s", '"chat-42"'], ["t", "):"]],
  [["t", "    "], ["k", "with"], ["t", " tw.generation("], ["s", '"anthropic.messages"'], ["t", ","]],
  [["t", "                       model="], ["s", '"claude-haiku-5-5"'], ["t", ","]],
  [["t", "                       prompt=messages) "], ["k", "as"], ["t", " gen:"]],
  [["t", "        reply = call_the_llm(messages)"]],
  [["t", "        gen.set_output(reply, prompt_tokens="], ["n", "9"], ["t", ", completion_tokens="], ["n", "3"], ["t", ")"]],
];
const SNIPPET_TEXT = SNIPPET.map((line) => line.map(([, text]) => text).join("")).join("\n");

interface Cta {
  href: string;
  label: string;
}

interface CtaPlan {
  primary: Cta;
  secondary: Cta | null;
  note: string | null;
}

function planCtas(opts: { ready: boolean; demo: boolean; video: string | null; failedDemo: boolean }): CtaPlan {
  const videoCta: Cta | null = opts.video ? { href: opts.video, label: "Watch the 8-minute demo" } : null;
  const repoCta: Cta = { href: REPO_URL, label: "Read the code on GitHub" };

  if (opts.ready) {
    return {
      primary: opts.demo
        ? { href: "/demo", label: "Open the live dashboard" }
        : { href: "/overview", label: "Open the dashboard" },
      secondary: videoCta ?? repoCta,
      note: opts.demo ? "Demo project. No sign-in." : "Sign-in required.",
    };
  }
  const stillWorks = videoCta ? "The recording and the code are still available." : "The code is still on GitHub.";
  return {
    primary: videoCta ?? repoCta,
    secondary: videoCta ? repoCta : null,
    note: opts.failedDemo
      ? `The demo couldn't open a session just now. ${stillWorks}`
      : `The live cluster is offline right now. ${stillWorks}`,
  };
}

const TOKEN_CLASS: Record<Exclude<TokenKind, "t">, string> = {
  k: styles.codeKw,
  s: styles.codeStr,
  n: styles.codeNum,
  c: styles.codeComment,
};

const FAQ: Array<{ q: string; a: ReactNode }> = [
  {
    q: "How is this different from Langfuse, LangSmith or Helicone?",
    a: "Those cover tracing, evals and alerts well. Tracewell adds a check that every batch arrived and a way to replay the ones that didn't. If you don't need that proof, a hosted tool is less to operate.",
  },
  {
    q: "Will the SDK slow down my app?",
    a: "The SDK queues each trace when it ends and sends it from a background thread. Your LLM call never waits on Tracewell.",
  },
  {
    q: "What happens when part of Tracewell goes down?",
    a: "If Redis fails, ingest keeps accepting traces. Kafka keeps 3 copies of each message and needs 2 in sync, so losing one broker shouldn't stop writes. If ingest is fully down, the SDK retries for about 15 seconds with the same key, then drops the batch, and that batch shows up as a gap on the integrity page.",
  },
  {
    q: "Where does my data live?",
    a: "In your cluster. Traces, spans and eval scores go to ClickHouse. API keys, projects and alert rules go to Postgres.",
  },
  {
    q: "Is it production-ready?",
    a: "Not yet. Tracewell was built for CMPE 273 (Distributed Systems). The demo serves plain HTTP, has no backups, and runs single instances of Postgres and Redis. It's suited to evaluation and to reading the design.",
  },
];

/** Inline code token. Marked translate="no" so browser translation leaves commands and status codes alone. */
function Code({ children }: { children: ReactNode }): ReactNode {
  return (
    <code className={styles.inlineCode} translate="no">
      {children}
    </code>
  );
}

function ArrowIcon(): ReactNode {
  return (
    <svg className={styles.arrow} width="16" height="16" viewBox="0 0 16 16" fill="none" aria-hidden="true">
      <path d="M3 8h10M9 4l4 4-4 4" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  );
}

function CheckIcon(): ReactNode {
  return (
    <svg className={styles.check} width="16" height="16" viewBox="0 0 16 16" fill="none" aria-hidden="true">
      <circle cx="8" cy="8" r="7" stroke="currentColor" strokeWidth="1.3" />
      <path d="M5 8.2l2 2L11 6" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  );
}

function CtaButtons({ plan }: { plan: CtaPlan }): ReactNode {
  return (
    <div className={styles.ctas}>
      <div className={styles.ctaRow}>
        <a className={styles.btnPrimary} href={plan.primary.href}>
          {plan.primary.label}
          <ArrowIcon />
        </a>
        {plan.secondary ? (
          <a className={styles.btnSecondary} href={plan.secondary.href}>
            {plan.secondary.label}
          </a>
        ) : null}
      </div>
      {plan.note ? <p className={styles.ctaNote}>{plan.note}</p> : null}
    </div>
  );
}

/** Tracewell's mark: a run of batches with one slot open. */
function Mark(): ReactNode {
  return (
    <svg className={styles.mark} width="22" height="18" viewBox="0 0 22 18" aria-hidden="true">
      <rect x="0" y="2" width="4" height="14" rx="1" fill="currentColor" />
      <rect x="6" y="2" width="4" height="14" rx="1" fill="currentColor" />
      <rect x="12.5" y="2.5" width="3" height="13" rx="0.8" fill="none" stroke="currentColor" strokeDasharray="2 1.5" />
      <rect x="18" y="2" width="4" height="14" rx="1" fill="currentColor" />
    </svg>
  );
}

function GitHubIcon(): ReactNode {
  return (
    <svg width="18" height="18" viewBox="0 0 16 16" aria-hidden="true">
      <path
        fill="currentColor"
        d="M8 0C3.58 0 0 3.58 0 8c0 3.54 2.29 6.53 5.47 7.59.4.07.55-.17.55-.38 0-.19-.01-.82-.01-1.49-2.01.37-2.53-.49-2.69-.94-.09-.23-.48-.94-.82-1.13-.28-.15-.68-.52-.01-.53.63-.01 1.08.58 1.23.82.72 1.21 1.87.87 2.33.66.07-.52.28-.87.51-1.07-1.78-.2-3.64-.89-3.64-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82.64-.18 1.32-.27 2-.27.68 0 1.36.09 2 .27 1.53-1.04 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.27.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48 0 1.07-.01 1.93-.01 2.2 0 .21.15.46.55.38A8.013 8.013 0 0016 8c0-4.42-3.58-8-8-8z"
      />
    </svg>
  );
}

const HEADLINE = "Find the LLM traces that never made it to your dashboard";

export default async function LandingPage({ searchParams }: PageProps<"/">): Promise<ReactNode> {
  const sp = await searchParams;
  const failedDemo = sp.demo === "unavailable";
  // Skip the probe when /demo has just reported a failure.
  const ready = failedDemo ? false : await isDashboardReady();
  const plan = planCtas({ ready, demo: isDemoMode(), video: demoVideoUrl(), failedDemo });
  // The header repeats the primary button, unless that button is the GitHub link already shown there.
  const navCta = plan.primary.href === REPO_URL ? null : plan.primary;

  return (
    <div className={`${geist.variable} ${geistMono.variable} ${styles.page}`}>
      {/* Themes the viewport (background, scrollbar) for this page only; removed again when the visitor leaves. */}
      <style>{"html{background:#000;scrollbar-color:#34343a #000;scroll-padding-top:88px}"}</style>
      <a className={styles.skip} href="#main">
        Skip to content
      </a>
      <header className={styles.top}>
        <div className={`${styles.wrap} ${styles.topInner}`}>
          <span className={styles.brand} translate="no">
            <Mark />
            Tracewell
          </span>
          <nav className={styles.nav} aria-label="Site">
            <a className={styles.topLink} href={REPO_URL}>
              <GitHubIcon />
              GitHub
            </a>
            {navCta ? (
              <a className={styles.navCta} href={navCta.href}>
                {navCta.label}
              </a>
            ) : null}
          </nav>
        </div>
      </header>

      <SmoothScroll className={styles.scroller}>
        <main id="main" tabIndex={-1} className={styles.main}>
          <section className={styles.hero}>
            <div className={styles.wrap}>
              <h1 className={styles.headline}>
                {HEADLINE.split(" ").map((word, i) => (
                  <span key={i}>
                    <span className={styles.word} style={{ "--w": i } as CSSProperties}>
                      {word}
                    </span>{" "}
                  </span>
                ))}
              </h1>
              <p className={`${styles.lede} ${styles.in1}`}>
                Tracewell records every prompt, completion, cost and eval score from your Python or
                TypeScript app. The SDK numbers each batch it sends, so when one fails to reach storage,
                you see the missing number and replay it.
              </p>
              <div className={styles.in2}>
                <CtaButtons plan={plan} />
              </div>
              <p className={`${styles.stack} ${styles.in3}`}>
                Self-hosted LLM observability on Kafka and ClickHouse
              </p>
            </div>
            <div className={`${styles.wrap} ${styles.ribbonSlot} ${styles.in4}`}>
              <SequenceRibbon />
            </div>
          </section>

          <section className={styles.proof} aria-label="Measured results">
            <div className={styles.wrap}>
              <dl className={styles.ledger}>
                <div className={styles.entry}>
                  <dt className={styles.figure}>100 of 100</dt>
                  <dd className={styles.entryLabel}>
                    traces stored, 0 duplicates, after killing the writer mid-run
                  </dd>
                </div>
                <div className={styles.entry}>
                  <dt className={styles.figure}>5,976</dt>
                  <dd className={styles.entryLabel}>load-test requests across 12 tenants, 0 failed</dd>
                </div>
                <div className={styles.entry}>
                  <dt className={styles.figure}>2.76 ms</dt>
                  <dd className={styles.entryLabel}>
                    p95 for one project while another was flooded at 500 req/s
                  </dd>
                </div>
              </dl>
              <p className={styles.footnote}>
                Measured on a single-machine Docker Compose stack. Source:{" "}
                <a href={REPORT_URL}>project report §3.5–3.6</a>.
              </p>
            </div>
          </section>

          <section className={styles.section}>
            <div className={`${styles.wrap} ${styles.split}`}>
              <h2 className={styles.h2}>A dropped batch leaves no error in your dashboard</h2>
              <div className={styles.prose}>
                <p>
                  When a collector restarts or a write times out, the trace isn&apos;t there, and the charts
                  render anyway. You find the hole weeks later, when dashboard spend comes in under the
                  provider&apos;s invoice or an incident timeline skips the request you needed.
                </p>
                <p>
                  Tracewell keeps count on both ends. Each SDK process tags its batches 1, 2, 3 and so on.
                  The writer logs every batch it stores. The integrity page compares the two lists and names
                  any number that&apos;s missing.
                </p>
              </div>
            </div>
          </section>

          <section className={styles.section} aria-label="What you get">
            <div className={styles.wrap}>
              <article className={styles.lead}>
                <h2 className={styles.h2}>Spend totals you can reconcile against the invoice</h2>
                <div className={styles.prose}>
                  <p>
                    A retry resends the same idempotency key, and storage collapses repeats, so a batch sent
                    twice is counted once. A batch that fails three times goes to a dead-letter queue, where{" "}
                    <Code>dlq-replay</Code> shows it and sends it again with
                    one command.
                  </p>
                  <p>
                    When the integrity page reads 0 open gaps and 0 dead-lettered messages, your cost and
                    token totals cover every batch the SDK sent.
                  </p>
                  <p className={styles.leadProof}>
                    <CheckIcon />
                    Writer killed mid-run: 100 of 100 traces stored, none doubled.
                  </p>
                </div>
              </article>
              <div className={styles.points}>
                <article className={styles.point}>
                  <div className={styles.pointText}>
                    <h3 className={styles.h3}>One team&apos;s traffic spike stays in that team&apos;s project</h3>
                    <p>
                      Each project gets its own rate limit, 200 requests per second by default. Past that,
                      its requests get <Code>429</Code> with{" "}
                      <Code>Retry-After</Code>, and other projects
                      don&apos;t notice. The project always comes from the API key, never from the request,
                      and a trace URL from another org returns{" "}
                      <Code>404</Code>.
                    </p>
                  </div>
                  <LimitLanes />
                </article>
                <article className={`${styles.point} ${styles.pointFlip}`}>
                  <div className={styles.pointText}>
                    <h3 className={styles.h3}>A Slack alert that opens the exact traces that set it off</h3>
                    <p>
                      PII, toxicity, latency, empty-completion and LLM-judge evals run after a trace is
                      stored, outside your request path. Alert rules on error rate, p95 latency or cost
                      check a sliding window every 10 seconds. The Slack message links to the trace list for
                      that time window.
                    </p>
                  </div>
                  <WindowBars />
                </article>
              </div>
            </div>
          </section>

          <section className={styles.section}>
            <div className={styles.wrap}>
              <h2 className={`${styles.h2} ${styles.h2Wide}`}>
                Three steps from your first LLM call to a checked run
              </h2>
              <div className={styles.how}>
                <div className={styles.window}>
                  <div className={styles.windowBar}>
                    <span className={styles.windowTab}>Python SDK</span>
                    <CopyButton className={styles.copy} text={SNIPPET_TEXT} />
                  </div>
                  <pre className={styles.code} role="region" aria-label="Python SDK example" tabIndex={0} translate="no">
                    <code>
                      {SNIPPET.map((line, i) => (
                        <span key={i} className={styles.codeLine}>
                          {line.map(([kind, text], j) =>
                            kind === "t" ? text : (
                              <span key={j} className={TOKEN_CLASS[kind]}>
                                {text}
                              </span>
                            ),
                          )}
                        </span>
                      ))}
                    </code>
                  </pre>
                </div>
                <ol className={styles.steps}>
                  <li className={styles.step}>
                    <h3 className={styles.h3}>Wrap your LLM call</h3>
                    <p>
                      Python 3.11+ with no runtime dependencies. The TypeScript SDK sends over HTTP or gRPC.
                    </p>
                  </li>
                  <li className={styles.step}>
                    <h3 className={styles.h3}>Ingest answers 202 and moves on</h3>
                    <p>
                      Batches go onto Kafka, where storage, evals and alerting each read at their own pace. A
                      slow judge model never delays a trace being stored.
                    </p>
                  </li>
                  <li className={styles.step}>
                    <h3 className={styles.h3}>Check the integrity page</h3>
                    <p>
                      It shows sent and stored batches for every SDK instance. Green means contiguous. A red
                      number is a gap, and <Code>dlq-replay replay</Code>{" "}
                      closes it.
                    </p>
                  </li>
                </ol>
              </div>
            </div>
          </section>

          <section className={styles.section}>
            <div className={`${styles.wrap} ${styles.split}`}>
              <h2 className={styles.h2}>Free to run. You pay only for your own cluster.</h2>
              <div className={styles.offer}>
                <p className={styles.offerText}>
                  Tracewell runs locally with <Code>docker compose up</Code>,
                  and on Kubernetes from one Helm chart (kind or AWS EKS). The reference cluster is 3{" "}
                  <Code>t3.large</Code> nodes, which we estimate at about $0.40
                  an hour on demand. If you&apos;d rather have a hosted tool you can sign into today, Helicone
                  or LangSmith will get you there faster.
                </p>
                <div className={styles.faq}>
                  {FAQ.map((item) => (
                    <details key={item.q} className={styles.faqItem}>
                      <summary className={styles.faqQ}>{item.q}</summary>
                      <p className={styles.faqA}>{item.a}</p>
                    </details>
                  ))}
                </div>
              </div>
            </div>
          </section>

          <section className={styles.final}>
            <div className={styles.wrap}>
              <h2 className={styles.finalTitle}>See which batches arrived, instance by instance</h2>
              <p className={styles.finalBody}>
                The demo project receives traces from the Python and TypeScript example apps. Open its
                integrity page to see sent and stored batches for each SDK instance, then open any trace to
                see its spans and eval scores.
              </p>
              <CtaButtons plan={plan} />
              <p className={styles.finalLink}>
                <a href={REPORT_URL}>
                  Read the architecture on GitHub
                  <ArrowIcon />
                </a>
              </p>
            </div>
          </section>
        </main>

        <footer className={styles.footer}>
          <div className={`${styles.wrap} ${styles.footerInner}`}>
            <span className={styles.footerBrand} translate="no">
              <Mark />
              Tracewell, built for CMPE 273 Distributed Systems.
            </span>
            <a href={REPO_URL}>Source on GitHub</a>
          </div>
        </footer>
      </SmoothScroll>
    </div>
  );
}
