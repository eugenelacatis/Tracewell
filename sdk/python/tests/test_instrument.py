"""wrap() against the real Anthropic SDK, with a fake network underneath it."""

import asyncio
import json
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer

import anthropic
import httpx2
import pytest

import tracewell
from tracewell import Tracewell, instrument
from tracewell.exporter import Response
from tracewell.pricing import cost_usd


class Recorder:
    def __init__(self) -> None:
        self.bodies: list[dict] = []

    def __call__(self, body: bytes) -> Response:
        self.bodies.append(json.loads(body))
        return Response(202)

    def spans(self) -> list[dict]:
        return [s for b in self.bodies for t in b["traces"] for s in t["spans"]]


class FakeAPI:
    """Answers each Messages request with the next canned reply, and keeps what was sent."""

    def __init__(self) -> None:
        self.requests: list[dict] = []
        self.content: list[dict] = [{"type": "text", "text": "Hello!"}]
        self.model = "claude-haiku-5-5"
        self.usage: dict = {"input_tokens": 1000, "output_tokens": 500}
        self.status = 200

    def __call__(self, request: httpx2.Request) -> httpx2.Response:
        self.requests.append(json.loads(request.content))
        if self.status != 200:
            error = {"type": "error", "error": {"type": "invalid_request_error", "message": "nope"}}
            return httpx2.Response(self.status, json=error)
        return httpx2.Response(
            200,
            json={
                "id": "msg_1",
                "type": "message",
                "role": "assistant",
                "model": self.model,
                "content": self.content,
                "stop_reason": "end_turn",
                "stop_sequence": None,
                "usage": self.usage,
            },
        )


@pytest.fixture
def rec() -> Recorder:
    return Recorder()


@pytest.fixture
def tw(rec: Recorder) -> Tracewell:
    return Tracewell(api_key="k", transport=rec, flush_interval_s=60)


@pytest.fixture
def api() -> FakeAPI:
    return FakeAPI()


def sync_client(api: FakeAPI) -> anthropic.Anthropic:
    http = anthropic.DefaultHttpxClient(transport=httpx2.MockTransport(api))
    return anthropic.Anthropic(api_key="x", http_client=http, max_retries=0)


ASK = {"model": "claude-haiku-5-5", "max_tokens": 100, "messages": [{"role": "user", "content": "hi"}]}


def test_records_a_call(tw: Tracewell, rec: Recorder, api: FakeAPI):
    client = tracewell.wrap(sync_client(api), tw)
    reply = client.messages.create(**ASK, system="Be brief.")
    tw.flush()

    assert reply.content[0].text == "Hello!"  # the caller gets the SDK's own response
    [span] = rec.spans()
    assert (span["name"], span["kind"], span["status"]) == (
        "anthropic.messages",
        "SPAN_KIND_GENERATION",
        "STATUS_OK",
    )
    gen = span["generation"]
    assert (gen["provider"], gen["model"], gen["completion"]) == ("anthropic", "claude-haiku-5-5", "Hello!")
    assert json.loads(gen["prompt"]) == [
        {"role": "system", "content": "Be brief."},
        {"role": "user", "content": "hi"},
    ]
    assert gen["params"] == {"max_tokens": 100}
    assert gen["usage"] == {
        "promptTokens": 1000,
        "completionTokens": 500,
        "totalTokens": 1500,
        "costUsd": pytest.approx(1000 * 0.10e-6 + 500 * 0.50e-6),
    }
    assert span["metadata"] == {"stop_reason": "end_turn"}


def test_tool_loop_nests_under_the_trace_and_tool_calls_are_recorded(
    tw: Tracewell, rec: Recorder, api: FakeAPI
):
    client = tracewell.wrap(sync_client(api), tw)
    tool = {"name": "lookup", "description": "d", "input_schema": {"type": "object"}}
    messages = [{"role": "user", "content": "where is txn_1?"}]
    with tw.trace("chat", session_id="s1"), tw.span("turn", kind="chain") as turn:
        api.content = [{"type": "tool_use", "id": "toolu_1", "name": "lookup", "input": {"id": "txn_1"}}]
        first = client.messages.create(**{**ASK, "messages": messages}, tools=[tool])
        messages.append({"role": "assistant", "content": first.content})  # SDK block objects
        messages.append(
            {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_1", "content": "ok"}]}
        )
        api.content = [{"type": "text", "text": "Posted."}]
        client.messages.create(**{**ASK, "messages": messages}, tools=[tool])
    tw.flush()

    one, two, parent = rec.spans()
    assert one["parentSpanId"] == two["parentSpanId"] == turn.span_id == parent["spanId"]
    assert one["generation"]["completion"] == '[tool_use] lookup {"id": "txn_1"}'
    assert one["generation"]["params"]["tools"] == ["lookup"]
    assert len(json.loads(one["generation"]["prompt"])) == 1  # not the messages appended afterwards
    assert json.loads(two["generation"]["prompt"])[1]["content"][0]["name"] == "lookup"
    assert two["generation"]["completion"] == "Posted."


def test_api_error_marks_the_span_and_is_reraised(tw: Tracewell, rec: Recorder, api: FakeAPI):
    client = tracewell.wrap(sync_client(api), tw)
    api.status = 400
    with pytest.raises(anthropic.BadRequestError):
        client.messages.create(**ASK)
    tw.flush()

    [span] = rec.spans()
    assert span["status"] == "STATUS_ERROR" and "BadRequestError" in span["errorMessage"]


def test_async_client(tw: Tracewell, rec: Recorder, api: FakeAPI):
    async def run() -> str:
        http = anthropic.DefaultAsyncHttpxClient(transport=httpx2.MockTransport(api))
        client = tracewell.wrap(anthropic.AsyncAnthropic(api_key="x", http_client=http), tw)
        reply = await client.messages.create(**ASK)
        return reply.content[0].text

    assert asyncio.run(run()) == "Hello!"
    tw.flush()
    [span] = rec.spans()
    assert span["generation"]["completion"] == "Hello!"
    assert span["generation"]["usage"]["completionTokens"] == 500


def test_beta_messages_and_model_that_answered(tw: Tracewell, rec: Recorder, api: FakeAPI):
    client = tracewell.wrap(sync_client(api), tw)
    api.model = "claude-opus-4-8"  # e.g. a server-side fallback
    client.beta.messages.create(**{**ASK, "model": "claude-opus-5-5"})
    tw.flush()

    [span] = rec.spans()
    assert span["generation"]["model"] == "claude-opus-4-8"
    assert span["generation"]["usage"]["costUsd"] == pytest.approx(1000 * 5e-6 + 500 * 25e-6)


def test_unknown_model_has_no_cost(tw: Tracewell, rec: Recorder, api: FakeAPI):
    client = tracewell.wrap(sync_client(api), tw)
    api.model = "claude-something-new"
    client.messages.create(**ASK)
    tw.flush()

    [span] = rec.spans()
    assert span["generation"]["usage"]["costUsd"] == 0.0


def test_wrapping_twice_records_once(tw: Tracewell, rec: Recorder, api: FakeAPI):
    client = tracewell.wrap(tracewell.wrap(sync_client(api), tw), tw)
    client.messages.create(**ASK)
    tw.flush()
    assert len(rec.spans()) == 1


def test_one_shot_iterables_still_reach_the_api(tw: Tracewell, rec: Recorder, api: FakeAPI):
    client = tracewell.wrap(sync_client(api), tw)
    client.messages.create(**{**ASK, "messages": (m for m in ASK["messages"])})
    tw.flush()

    assert api.requests[0]["messages"] == ASK["messages"]
    [span] = rec.spans()
    assert json.loads(span["generation"]["prompt"]) == ASK["messages"]


def test_raw_response_calls_are_passed_through(tw: Tracewell, rec: Recorder, api: FakeAPI):
    client = tracewell.wrap(sync_client(api), tw)
    raw = client.messages.with_raw_response.create(**ASK)
    tw.flush()

    assert raw.parse().content[0].text == "Hello!"
    assert rec.spans() == []


@pytest.fixture
def ingest():
    """A local stand-in for ingest-svc that keeps each POST it receives."""
    posts: list[tuple[str, str, dict]] = []

    class Handler(BaseHTTPRequestHandler):
        def do_POST(self):
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            posts.append((self.path, self.headers["Authorization"], body))
            self.send_response(202)
            self.end_headers()

        def log_message(self, *args):
            pass

    server = HTTPServer(("127.0.0.1", 0), Handler)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    yield f"http://127.0.0.1:{server.server_port}", posts
    server.shutdown()
    server.server_close()


def test_one_line_setup_reads_env_and_sends_to_ingest(ingest, api: FakeAPI, monkeypatch):
    host, posts = ingest
    monkeypatch.setenv("TRACEWELL_HOST", host)
    monkeypatch.setenv("TRACEWELL_API_KEY", "tw_test_key")
    monkeypatch.setattr(instrument, "_default", None)

    client = tracewell.wrap(sync_client(api))  # no Tracewell passed
    client.messages.create(**ASK)
    instrument._default.flush()

    [(path, auth, batch)] = posts
    assert (path, auth) == ("/v1/ingest", "Bearer tw_test_key")
    [trace] = batch["traces"]
    assert trace["name"] == "anthropic.messages"  # a call outside any trace gets its own
    assert trace["spans"][0]["generation"]["completion"] == "Hello!"


def usage(**fields):
    return anthropic.types.Usage.model_validate({"input_tokens": 0, "output_tokens": 0, **fields})


def test_cost_counts_cache_tokens_and_modifiers():
    cached = usage(
        input_tokens=1_000_000,
        cache_read_input_tokens=1_000_000,
        cache_creation_input_tokens=2_000_000,
        cache_creation={"ephemeral_5m_input_tokens": 1_000_000, "ephemeral_1h_input_tokens": 1_000_000},
    )
    assert cost_usd("claude-sonnet-5-5", cached) == pytest.approx(2 + 0.10 + 2.50 + 4)
    assert cost_usd("claude-haiku-4-5-20251001", usage(input_tokens=1_000_000)) == pytest.approx(1)
    fast_us = usage(output_tokens=1_000_000, speed="fast", inference_geo="us")
    assert cost_usd("claude-opus-5-5", fast_us) == pytest.approx(20 * 2 * 1.1)


def test_haiku_5_5_long_prompt_price():
    assert cost_usd("claude-haiku-5-5", usage(input_tokens=100_000)) == pytest.approx(0.01)
    assert cost_usd("claude-haiku-5-5", usage(input_tokens=100_001)) == pytest.approx(0.0500005)
