import random
import socket
import threading
import time

import pytest
import uvicorn

from fernpay import traffic
from fernpay.agent import Fern as Agent
from fernpay.app import create_app
from fernpay.data import EMPLOYEES


@pytest.fixture
def fern_url(client, tw, claude):
    """The real Fern app on a free local port, backed by the fake Claude."""
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        port = s.getsockname()[1]
    server = uvicorn.Server(uvicorn.Config(create_app(Agent(client, tw)), port=port, log_level="warning"))
    thread = threading.Thread(target=server.run, daemon=True)
    thread.start()
    deadline = time.monotonic() + 10
    while not server.started:
        assert time.monotonic() < deadline, "Fern didn't start"
        time.sleep(0.02)
    yield f"http://127.0.0.1:{port}"
    server.should_exit = True
    thread.join(5)


def test_every_scenario_uses_real_employees():
    for _, chats in traffic.SCENARIOS.values():
        assert chats and all(c.employee_id in EMPLOYEES and c.messages for c in chats)
    assert set(traffic.SEED_WEIGHTS) == set(traffic.SCENARIOS)


def test_seed_plan_has_every_scenario_and_is_repeatable():
    plan = traffic.seed_plan(30, random.Random(7))
    assert len(plan) == 30 and {name for name, _ in plan} == set(traffic.SCENARIOS)
    assert plan == traffic.seed_plan(30, random.Random(7))
    assert [n for n, _ in plan].count("normal") > 10


def test_loop_trigger_warms_up_the_latency_window():
    plan = traffic.trigger_plan("runaway_loop", random.Random(1))
    assert [n for n, _ in plan] == ["normal"] * traffic.LOOP_WARMUP_CHATS + ["runaway_loop"]
    assert [n for n, _ in traffic.trigger_plan("happy", random.Random(1))] == ["happy"]


def test_trigger_drives_a_real_session(fern_url, claude, rec, tw, capsys):
    claude.call("lookup_transaction", {"query": "uber"})
    claude.say("Rideshare is blocked on your card.")

    assert (
        traffic.main(["--url", fern_url, "--dashboard-url", "https://app.example/", "trigger", "happy"]) == 0
    )
    tw.flush()

    out = capsys.readouterr().out
    [trace] = rec.traces()
    assert claude.requests[0]["messages"][0]["content"] == "Why was my Uber charge declined?"
    assert f"https://app.example/traces/{trace['traceId']}" in out
    assert "done: 1 chats ok, 0 failed, 2 Claude calls" in out


def test_multi_turn_chats_share_a_session(fern_url, claude):
    claude.say("It posted.")
    claude.say("Yes, it's over $75.")
    chat = traffic.Chat("emp_ben", ("Status of my GitHub charge?", "Do I need a receipt?"))

    result = traffic.Fern(fern_url).chat("normal", chat)

    assert (result.error, result.turns, result.steps) == ("", 2, 2)
    assert [m["role"] for m in claude.requests[1]["messages"]] == ["user", "assistant", "user"]


def test_seed_counts_failures(fern_url, claude, capsys):
    claude.status = 500  # Fern answers, but marks the reply as an error
    assert traffic.main(["--url", fern_url, "--random-seed", "3", "seed", "--count", "5"]) == 1
    out = capsys.readouterr().out
    assert out.count("ERROR") == 5 and "0 chats ok, 5 failed" in out


def test_unreachable_fern_is_an_error_not_a_crash(capsys):
    assert traffic.main(["--url", "http://127.0.0.1:9", "trigger", "happy"]) == 1
    assert "ERROR" in capsys.readouterr().out


def test_list(capsys):
    assert traffic.main(["list"]) == 0
    out = capsys.readouterr().out
    assert all(name in out for name in traffic.SCENARIOS)
