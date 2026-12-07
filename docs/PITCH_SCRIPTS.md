# Tracewell demo notes and business summary

## What Tracewell is (business perspective)

When a company ships an AI feature like a support chatbot or a coding assistant, regular app monitoring stops being enough. A normal web server either returns 200 OK or throws an error. An AI feature can return 200 OK while costing ten times more than expected, leaking a customer's Social Security number, or giving a toxic answer.

Companies run into four real problems once they put LLMs in front of paying users:

1. Blind spots on cost and quality. Engineering and finance teams cannot see which feature, model, or customer is driving their API bill up, or when answers start getting slow or bad.
2. Safety checks slow down the app. If a team checks every reply for toxicity or leaked personal data before sending it to the user, the chat feels sluggish.
3. Silent data loss during outages. Most monitoring tools quietly drop logs when traffic spikes or a server restarts. If 5% of your traces disappear, your cost reports and error rates are wrong and nobody notices.
4. Noisy tenants. If a platform serves multiple teams or enterprise customers, one customer running a runaway script can overwhelm the system and degrade service for everyone else.

Tracewell solves those four problems as a hosted observability platform running live on AWS:

- Every AI request gets logged in the background (prompts, replies, latency, token count, and dollar cost) without slowing down the user's app.
- Background workers automatically score replies for latency, blank outputs, leaked PII (emails, phone numbers, SSNs, credit cards), toxicity, and optional LLM quality checks.
- Teams can set spend, error, or latency thresholds and get a Slack alert with a direct link to the exact time window in the dashboard.
- Each customer or team is isolated with their own rate limit and private data view so one noisy account cannot slow down or view another.
- Every batch of traces is numbered in sequence. If a server crashes or a message fails, the Integrity page flags the exact missing batch number and lets an operator replay it until zero data is missing. That provable completeness is what separates Tracewell from tools like LangSmith or Helicone, which only show you whatever happened to arrive.

## Demo bullet points by person

Robbie runs `./docs/demo.sh` on his Mac. Everyone speaks when their part comes up on screen.

### Eugene: opening (landing page at `/`)

- Start with the business problem: AI features can return 200 OK while burning money, leaking PII, or giving bad answers.
- Introduce Tracewell as a live LLM monitoring platform on AWS that tracks cost, latency, and safety in the background without slowing down the app.
- Point out our differentiator: provable completeness (we can prove no trace was silently lost, even during an outage).
- Click into the live demo dashboard (mention guest demo access works without creating an account) and hand off to Lucas.

### Lucas: Beat 1 (sending live traffic)

- Robbie presses Enter for Beat 1.
- Mention teams can plug Tracewell into both Python and TypeScript apps (HTTP and gRPC) using a shared contract.
- Explain that incoming traces are accepted in milliseconds and processed in the background so the customer's chatbot never waits on our database or safety checks.
- Show the 10 new traces landing in `/traces` within about two seconds, already scored for latency, PII, and toxicity.
- Hand back to Eugene.

### Eugene: Beat 1 cache and Beat 2 (tenant isolation)

- Point out the terminal showing `X-Cache: MISS` then `X-Cache: HIT` (repeat dashboard reads stay fast and cheap).
- Robbie presses Enter for Beat 2.
- Explain the scenario: one customer (`proj_demo`) is hammering the system at 500 requests per second (over their 200 req/s cap) while another customer (`proj_dev`) sends normal traffic.
- Show Grafana: the noisy customer gets rate-limited with 429s while the normal customer stays fast with zero errors.
- Open the printed `proj_demo` trace URL while logged in as `proj_dev` and show it returns 404 (customers cannot see or even guess whether another company's data exists).
- Hand off to Robbie.

### Robbie: Beat 3 (scaling) and Beat 4 (surviving an outage)

- Robbie presses Enter for Beat 3.
- Explain that traffic from 12 customers spreads evenly across 6 queues so the system scales horizontally.
- Point to the live watcher pane and Grafana: Kubernetes automatically spins up more workers as load rises, then drains the backlog back to zero.
- Robbie presses Enter for Beat 4.
- Tell the room we are now simulating a bad day in production: while 500 traces are actively flowing in, the script kills a message broker, kills a database replica, and kills the cache.
- Show the final check passing: all 500 of 500 traces made it to storage with zero duplicates, and the system kept accepting traffic even while the cache was down.
- Hand off to Lucas and Eugene.

### Lucas and Eugene: Beat 5 (proving nothing was lost)

- Lucas: explain that even when failures happen, teams need proof their billing and error numbers are complete. Every SDK numbers its batches (1, 2, 3...) so missing data shows up as a gap.
- Robbie presses Enter for Beat 5 (injects a simulated failure on batch #3).
- Eugene: refresh `/integrity` and point to Open gaps: 1, DLQ messages: 1, and the red `#3` badge.
- Robbie presses Enter to replay the dead-letter queue.
- Eugene: refresh `/integrity` again and show Open gaps back to 0, DLQ back to 0, and green `contiguous` status with no duplicate data.
- Hand off to Rosnita.

### Rosnita: Beat 6 (automated safety checks and Slack alerts)

- Explain that safety checks and alerting run independently in the background, so a slow check or a Slack outage never blocks trace collection.
- Highlight the business value of the evaluators: catches leaked PII (logging only counts, never storing the sensitive text itself) and toxic replies automatically.
- Show `/alerts` with the cost threshold rule enabled (point out cost alerts fire immediately on a single expensive call, while error-rate alerts wait for at least 5 calls so one glitch does not wake someone up).
- Robbie presses Enter for Beat 6 to send 2 traces.
- Show the Slack alert arriving and click the link to jump straight into the filtered time window in the live AWS dashboard.

### Quick wrap-up (one point each before Q&A)

- Lucas: one shared schema across Python, TypeScript, and Go, with guaranteed delivery and zero double-counting.
- Robbie: runs on AWS with replication and autoscaling, and for security only the dashboard and gateway are exposed to the public internet (databases, queues, and Grafana stay private inside AWS).
- Rosnita: automated safety and spend monitoring that catches problems in seconds without slowing down customer traffic.
- Eugene: built-in multi-tenancy, hashed API keys, server-enforced project boundaries, and `httpOnly` sessions so enterprise teams can share one platform safely.
