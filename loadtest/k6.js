// Tracewell load test. Two scenarios, both sending real IngestBatch JSON to POST /v1/ingest.
//
//   fanout_load     Spreads traffic evenly over the 12 load tenants (tw_load_61..72, seeded by
//                   deploy/migrations/postgres/003_loadtest_tenants.sql). traces.raw is keyed by project_id
//                   and those 12 projects hash to exactly 2 per partition, so all 6 partitions advance,
//                   every evals replica gets work, and ingest/evals CPU rises for the HPAs.
//   noisy_neighbor  Floods tw_demo_otherkey (proj_demo) at 500 rps, far over the 200 rps per-project limit,
//                   so most of it must come back 429. At the same time it times tw_dev_localkey (proj_dev)
//                   at 10 rps: the neighbor's flood must not slow it (p95 < 100 ms, all 202).
//
// Run (needs k6, or use the grafana/k6 image; BASE_URL must be reachable from where k6 runs):
//   k6 run loadtest/k6.js                                  both scenarios, one after the other
//   k6 run -e SCENARIO=fanout_load loadtest/k6.js          just the fan-out
//   k6 run -e SCENARIO=noisy_neighbor loadtest/k6.js       just the noisy neighbor
//   docker run --rm -i -v "$PWD/loadtest:/s:ro" -e BASE_URL=http://host.docker.internal:8080 \
//     grafana/k6 run /s/k6.js
//
// Settings (env vars, all optional):
//   BASE_URL        http://localhost:8080   the gateway. On EKS: the gateway NLB, e.g. http://<nlb-host>:8080
//   SCENARIO        all                     all | fanout_load | noisy_neighbor | probe_only
//                                           probe_only is just the 10 rps proj_dev probe, no flood: run it first to
//                                           see what that tenant's latency is on its own (the baseline)
//   PROBE_P95_MS    100                     the probe's p95 limit. 100 suits loopback/compose. Against a real
//                                           cluster a 202 already waits for the Kafka acks=all ack, so compare
//                                           the flooded p95 with the probe_only p95 and raise this to match
//   FANOUT_RPS      300                     total requests per second across the 12 tenants
//   FANOUT_DURATION 2m
//   FANOUT_TRACES   1                       traces per batch; more means more evals work per request
//   FLOOD_DURATION  30s                     how long noisy_neighbor runs
//
// Gateway limit: Envoy allows 1000 req/s across ALL clients (gateway/envoy.yaml), so keep FANOUT_RPS
// below about 900, or the gateway answers 429 before ingest does and fanout_load's failure threshold trips.
// Each tenant also has its own 200 rps limit in ingest, which FANOUT_RPS / 12 stays well under.
//
// Check the 6 partitions moved (before and after the run, the 6 numbers should all go up):
//   kind:    kubectl -n tracewell exec tracewell-dual-role-0 -- /opt/kafka/bin/kafka-get-offsets.sh \
//              --bootstrap-server localhost:9092 --topic traces.raw
//   compose: docker compose exec kafka /opt/kafka/bin/kafka-get-offsets.sh \
//              --bootstrap-server localhost:9092 --topic traces.raw
//   or watch consumer lag by partition in Grafana. Then: kubectl -n tracewell get hpa -w

import http from "k6/http";
import exec from "k6/execution";
import { check } from "k6";
import { Counter } from "k6/metrics";

const BASE_URL = (__ENV.BASE_URL || "http://localhost:8080").replace(/\/$/, "");
const WHICH = __ENV.SCENARIO || "all";
const FANOUT_RPS = Number(__ENV.FANOUT_RPS || 300);
const FANOUT_DURATION = __ENV.FANOUT_DURATION || "2m";
const FANOUT_TRACES = Number(__ENV.FANOUT_TRACES || 1);
const FLOOD_DURATION = __ENV.FLOOD_DURATION || "30s";
const PROBE_P95_MS = Number(__ENV.PROBE_P95_MS || 100);
const FLOOD_RPS = 500;
const PROBE_RPS = 10;

const LOAD_KEYS = Array.from({ length: 12 }, (_, i) => `tw_load_${61 + i}`);
const NOISY_KEY = "tw_demo_otherkey"; // proj_demo
const PROBE_KEY = "tw_dev_localkey"; // proj_dev

if (!["all", "fanout_load", "noisy_neighbor", "probe_only"].includes(WHICH)) {
  throw new Error(`SCENARIO must be all, fanout_load, noisy_neighbor or probe_only (got "${WHICH}")`);
}
if (!(PROBE_P95_MS > 0)) {
  throw new Error(`PROBE_P95_MS must be a positive number of milliseconds (got "${__ENV.PROBE_P95_MS}")`);
}
const runFanout = WHICH === "all" || WHICH === "fanout_load";
const runNoisy = WHICH === "all" || WHICH === "noisy_neighbor";
const runProbeOnly = WHICH === "probe_only";

function seconds(d) {
  const m = /^(\d+)(s|m|h)$/.exec(d);
  if (!m) throw new Error(`bad duration "${d}", use e.g. 30s or 2m`);
  return Number(m[1]) * { s: 1, m: 60, h: 3600 }[m[2]];
}

// With "all", the noisy neighbor goes first and the fan-out starts after it, so the two never share the
// gateway's 1000 req/s budget. The 10s gap lets the per-project rate-limit windows and queues settle.
const noisyEnd = seconds(FLOOD_DURATION);
const fanoutStart = runNoisy ? `${noisyEnd + 10}s` : "0s";

const scenarios = {};
const thresholds = {};

if (runProbeOnly) {
  // The baseline: the same probe with nobody flooding next to it. Same scenario name as the flooded run so
  // the output lines up, and the only threshold is that nothing fails.
  scenarios.noisy_neighbor_probe = {
    executor: "constant-arrival-rate",
    exec: "probe",
    rate: PROBE_RPS,
    timeUnit: "1s",
    duration: FLOOD_DURATION,
    preAllocatedVUs: 5,
    maxVUs: 20,
  };
  thresholds["http_req_failed{scenario:noisy_neighbor_probe}"] = ["rate==0"];
}

if (runNoisy) {
  scenarios.noisy_neighbor = {
    executor: "constant-arrival-rate",
    exec: "flood",
    rate: FLOOD_RPS,
    timeUnit: "1s",
    duration: FLOOD_DURATION,
    preAllocatedVUs: 100,
    maxVUs: 400,
  };
  scenarios.noisy_neighbor_probe = {
    executor: "constant-arrival-rate",
    exec: "probe",
    rate: PROBE_RPS,
    timeUnit: "1s",
    duration: FLOOD_DURATION,
    preAllocatedVUs: 5,
    maxVUs: 20,
  };
  // The point of the beat: the well-behaved tenant stays fast and is never throttled.
  thresholds["http_req_duration{scenario:noisy_neighbor_probe}"] = [`p(95)<${PROBE_P95_MS}`];
  thresholds["http_req_failed{scenario:noisy_neighbor_probe}"] = ["rate==0"];
  // ...while the flooder really was rate limited.
  thresholds["flood_rate_limited"] = ["count>0"];
}

if (runFanout) {
  scenarios.fanout_load = {
    executor: "constant-arrival-rate",
    exec: "fanout",
    rate: FANOUT_RPS,
    timeUnit: "1s",
    duration: FANOUT_DURATION,
    startTime: fanoutStart,
    preAllocatedVUs: 50,
    maxVUs: 300,
  };
  // Every request must be accepted: a 429 here means FANOUT_RPS is too high for the gateway or a tenant.
  thresholds["http_req_failed{scenario:fanout_load}"] = ["rate<0.01"];
}

export const options = {
  scenarios,
  thresholds,
  summaryTrendStats: ["avg", "med", "p(90)", "p(95)", "p(99)", "max"],
};

const floodAccepted = new Counter("flood_accepted");
const floodRateLimited = new Counter("flood_rate_limited");
const fanoutPerTenant = new Counter("fanout_requests_by_key");

// ---- payload ------------------------------------------------------------------------------------------

const HEX = "0123456789abcdef";
function hex(n) {
  let s = "";
  for (let i = 0; i < n; i++) s += HEX[Math.floor(Math.random() * 16)];
  return s;
}

// Module scope runs once per VU, so each VU is its own "SDK process": a random instance id and a batch
// counter, which makes idempotencyKey ("<instance>:<seq>") unique for every request this test sends.
const sdkInstanceId = hex(32);
let batchSeq = 0;

const PROMPT = JSON.stringify([{ role: "user", content: "Summarize the quarterly report in two sentences." }]);
const COMPLETION =
  "Revenue grew eight percent on strong subscription renewals, while costs stayed flat. " +
  "The team expects the same trend next quarter.";

function trace() {
  const traceId = hex(32);
  const start = Date.now() - 1200;
  const iso = (ms) => new Date(ms).toISOString();
  return {
    traceId,
    sessionId: `k6-${hex(8)}`,
    userId: `k6-user-${Math.floor(Math.random() * 50)}`,
    name: "k6 load test",
    tags: ["loadtest"],
    startTime: iso(start),
    endTime: iso(start + 1200),
    spans: [
      {
        spanId: hex(16),
        traceId,
        parentSpanId: "",
        name: "openai.chat",
        kind: "SPAN_KIND_GENERATION",
        startTime: iso(start + 100),
        endTime: iso(start + 1100),
        status: "STATUS_OK",
        generation: {
          provider: "openai",
          model: "gpt-4o-mini",
          prompt: PROMPT,
          completion: COMPLETION,
          params: { temperature: 0.2 },
          usage: { promptTokens: 12, completionTokens: 32, totalTokens: 44, costUsd: 0.000015 },
        },
        metadata: {},
      },
    ],
  };
}

function batch(nTraces) {
  batchSeq += 1;
  const traces = [];
  for (let i = 0; i < nTraces; i++) traces.push(trace());
  return JSON.stringify({
    idempotencyKey: `${sdkInstanceId}:${batchSeq}`,
    sdkInstanceId,
    batchSeq: String(batchSeq), // uint64 is a string in protojson
    traces,
  });
}

function ingest(key, nTraces, extra) {
  return http.post(`${BASE_URL}/v1/ingest`, batch(nTraces), {
    headers: { "Content-Type": "application/json", Authorization: `Bearer ${key}` },
    ...extra,
  });
}

// ---- setup: fail fast if the tenants aren't there --------------------------------------------------------

export function setup() {
  const keys = [];
  if (runFanout) keys.push(...LOAD_KEYS);
  if (runNoisy) keys.push(NOISY_KEY, PROBE_KEY);
  if (runProbeOnly) keys.push(PROBE_KEY);
  const bad = [];
  for (const key of keys) {
    const res = ingest(key, 1, { tags: { name: "setup" } });
    if (res.status !== 202) bad.push(`${key}: HTTP ${res.status}`);
  }
  if (bad.length) {
    exec.test.abort(
      `preflight failed for ${bad.length} key(s): ${bad.join(", ")}. ` +
        `Is BASE_URL (${BASE_URL}) right? A 401 means 003_loadtest_tenants.sql wasn't applied ` +
        `(re-run deploy/kind/up.sh or the compose migrate service).`
    );
  }
}

// ---- scenarios -------------------------------------------------------------------------------------------

// iterationInTest counts across all VUs of the scenario, so key i % 12 is exact round robin: each tenant
// gets FANOUT_RPS / 12 requests per second.
export function fanout() {
  const key = LOAD_KEYS[exec.scenario.iterationInTest % LOAD_KEYS.length];
  const res = ingest(key, FANOUT_TRACES);
  fanoutPerTenant.add(1, { key });
  check(res, { "fanout: 202 accepted": (r) => r.status === 202 });
}

export function flood() {
  // 429 is the expected answer to most of these, so it is not a failed request.
  const res = ingest(NOISY_KEY, 1, { responseCallback: http.expectedStatuses(202, 429) });
  if (res.status === 429) floodRateLimited.add(1);
  else if (res.status === 202) floodAccepted.add(1);
  check(res, { "flood: 202 or 429": (r) => r.status === 202 || r.status === 429 });
}

export function probe() {
  const res = ingest(PROBE_KEY, 1);
  check(res, { "probe: 202 accepted": (r) => r.status === 202 });
}
