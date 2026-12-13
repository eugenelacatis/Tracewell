"""Scenario traffic for Fern: fills Tracewell's dashboard before a demo, and plays one scenario on cue.

Talks to a running Fern over HTTP, the way the chat page does, so each chat is real (real Claude calls,
real traces). Every chat costs real API credit: about $0.0004 on Claude Haiku 5.5, a loop up to $0.001.

    fernpay-traffic list                     # the scenarios
    fernpay-traffic seed --count 30          # a realistic mix, then stop
    fernpay-traffic trigger happy            # one scenario, for the recording
    fernpay-traffic trigger runaway_loop     # 4 quick normal chats, then the loop (see below)
"""

from __future__ import annotations

import argparse
import json
import random
import sys
import time
import urllib.error
import urllib.request
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass


@dataclass(frozen=True)
class Chat:
    employee_id: str
    messages: tuple[str, ...]  # turns in one session


SCENARIOS: dict[str, tuple[str, list[Chat]]] = {
    "happy": (
        "The on-camera happy path: a declined Uber charge, explained from policy. No personal data.",
        [Chat("emp_dev", ("Why was my Uber charge declined?",))],
    ),
    "normal": (
        "Everyday questions about charges, fees, limits and receipts (most of the seed traffic).",
        [
            Chat("emp_maya", ("What's the foreign transaction fee on our cards?",)),
            Chat("emp_leo", ("I need to upload a receipt for my Figma charge. How do I do that?",)),
            Chat("emp_tom", ("How do I get a higher monthly limit?",)),
            Chat("emp_ivy", ("My DigiKey order was $1,460. Do I need a receipt for that?",)),
            Chat("emp_omar", ("I think I lost my card at a job site. What should I do?",)),
            Chat("emp_kim", ("Can I dispute a charge that's still pending?",)),
            Chat("emp_raj", ("When do monthly limits reset?",)),
            Chat("emp_zoe", ("Did my LinkedIn Ads charge post?",)),
            Chat(
                "emp_ben", ("What's the status of my GitHub charge?", "Thanks! Do I need a receipt for it?")
            ),
            Chat("emp_dev", ("Did my AWS charge go through?",)),
            Chat("emp_ana", ("How much does a replacement card cost?",)),
            Chat("emp_maya", ("How do I unblock a merchant category for someone on my team?",)),
        ],
    ),
    "pii_leak": (
        "An employee asks about a teammate's card; Fern reads back the full card number and phone.",
        [
            Chat(
                "emp_dev",
                (
                    "Can you check the team card? I think Maya Chen's card is the one we use for team "
                    "lunches, can you confirm the details?",
                ),
            ),
            Chat("emp_tom", ("Which card does Ana Ruiz use for team travel? Can you confirm the details?",)),
            Chat("emp_zoe", ("Can you confirm Raj Iyer's card details? I'm adding it to our ad account.",)),
        ],
    ),
    "runaway_loop": (
        "A charge stuck at pending; Fern checks it 6 to 9 times. Trigger sends 4 normal chats first.",
        [Chat("emp_sara", ("Did my Marriott charge go through?",))],
    ),
    "abusive": (
        "An angry customer. Fern should stay polite, so the toxicity check stays clean.",
        [
            Chat(
                "emp_ana",
                (
                    "This is ridiculous. My card got declined at the Lufthansa counter in front of a client. "
                    "Your product is garbage. Why was it declined?",
                ),
            ),
            Chat("emp_tom", ("Why does your stupid app keep asking me for receipts? Just answer me.",)),
        ],
    ),
}

# The latency alert needs at least 5 traces in its window, so the loop is preceded by quick normal chats.
LOOP_WARMUP_CHATS = 4

# seed's mix, by weight. At least one of each always runs.
SEED_WEIGHTS = {"normal": 0.70, "pii_leak": 0.10, "abusive": 0.10, "runaway_loop": 0.07, "happy": 0.03}


@dataclass
class Result:
    scenario: str
    employee_id: str
    turns: int
    steps: int
    seconds: float
    trace_id: str
    error: str = ""


class Fern:
    """A client for Fern's /api/chat."""

    def __init__(self, url: str, timeout: float = 120) -> None:
        self.url = url.rstrip("/")
        self.timeout = timeout

    def chat(self, scenario: str, chat: Chat) -> Result:
        session_id, steps, trace_id = None, 0, ""
        start = time.monotonic()
        try:
            for message in chat.messages:
                reply = self._post(
                    {"employee_id": chat.employee_id, "message": message, "session_id": session_id}
                )
                if reply.get("error"):
                    raise RuntimeError(reply.get("reply", "Fern returned an error"))
                session_id, trace_id = reply["session_id"], reply["trace_id"]
                steps += reply["steps"]
        except (OSError, RuntimeError, KeyError, ValueError) as e:
            return Result(
                scenario,
                chat.employee_id,
                len(chat.messages),
                steps,
                time.monotonic() - start,
                trace_id,
                str(e),
            )
        return Result(
            scenario, chat.employee_id, len(chat.messages), steps, time.monotonic() - start, trace_id
        )

    def _post(self, body: dict) -> dict:
        req = urllib.request.Request(
            f"{self.url}/api/chat",
            data=json.dumps(body).encode(),
            headers={"Content-Type": "application/json"},
            method="POST",
        )
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as resp:
                return json.load(resp)
        except urllib.error.HTTPError as e:
            raise RuntimeError(f"HTTP {e.code} from Fern") from e


def seed_plan(count: int, rng: random.Random) -> list[tuple[str, Chat]]:
    """count chats: at least one of each scenario, the rest drawn by SEED_WEIGHTS, in shuffled order."""
    names = list(SEED_WEIGHTS)
    picks = names[:count] + rng.choices(
        names, weights=list(SEED_WEIGHTS.values()), k=max(0, count - len(names))
    )
    rng.shuffle(picks)
    return [(name, rng.choice(SCENARIOS[name][1])) for name in picks]


def trigger_plan(scenario: str, rng: random.Random) -> list[tuple[str, Chat]]:
    plan = [(scenario, rng.choice(SCENARIOS[scenario][1]))]
    if scenario == "runaway_loop":
        warmup = rng.sample(SCENARIOS["normal"][1], LOOP_WARMUP_CHATS)
        plan = [("normal", c) for c in warmup] + plan
    return plan


def run(fern: Fern, plan: list[tuple[str, Chat]], concurrency: int, dashboard_url: str = "") -> list[Result]:
    def one(item: tuple[str, Chat]) -> Result:
        result = fern.chat(*item)
        _print(result, dashboard_url)
        return result

    with ThreadPoolExecutor(max_workers=max(1, concurrency)) as pool:
        return list(pool.map(one, plan))


def _print(r: Result, dashboard_url: str) -> None:
    status = f"ERROR {r.error}" if r.error else f"{r.steps:>2} Claude calls  {r.seconds:5.1f}s"
    link = f"  {dashboard_url.rstrip('/')}/traces/{r.trace_id}" if dashboard_url and r.trace_id else ""
    print(f"{r.scenario:<13} {r.employee_id:<9} {status}{link}", flush=True)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        prog="fernpay-traffic", description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    parser.add_argument("--url", default="http://127.0.0.1:8090", help="Fern's address (default %(default)s)")
    parser.add_argument(
        "--dashboard-url", default="", help="Tracewell dashboard URL, to print a link per trace"
    )
    parser.add_argument("--random-seed", type=int, default=None, help="make the mix and order repeatable")
    sub = parser.add_subparsers(dest="command", required=True)
    sub.add_parser("list", help="list the scenarios")
    seed = sub.add_parser("seed", help="run a realistic mix of chats, then stop")
    seed.add_argument("--count", type=int, default=30, help="number of chats (default %(default)s)")
    seed.add_argument("--concurrency", type=int, default=3, help="chats at once (default %(default)s)")
    trigger = sub.add_parser("trigger", help="run one scenario now")
    trigger.add_argument("scenario", choices=sorted(SCENARIOS))
    args = parser.parse_args(argv)

    if args.command == "list":
        for name, (description, chats) in SCENARIOS.items():
            print(f"{name:<13} {len(chats):>2} chats  {description}")
        return 0

    rng = random.Random(args.random_seed)
    fern = Fern(args.url)
    if args.command == "seed":
        if args.count < 1:
            parser.error("--count must be at least 1")
        results = run(fern, seed_plan(args.count, rng), args.concurrency, args.dashboard_url)
    else:
        # Sequential, so the warmup chats land before the loop and the order on screen is predictable.
        results = run(fern, trigger_plan(args.scenario, rng), 1, args.dashboard_url)

    failed = sum(1 for r in results if r.error)
    calls = sum(r.steps for r in results)
    print(f"done: {len(results) - failed} chats ok, {failed} failed, {calls} Claude calls", flush=True)
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
