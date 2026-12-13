import json
from collections.abc import Callable

import anthropic
import httpx2
import pytest
from tracewell import Tracewell
from tracewell.exporter import Response


class Recorder:
    """Stands in for ingest: keeps every batch the Tracewell SDK sends."""

    def __init__(self) -> None:
        self.bodies: list[dict] = []

    def __call__(self, body: bytes) -> Response:
        self.bodies.append(json.loads(body))
        return Response(202)

    def traces(self) -> list[dict]:
        return [t for b in self.bodies for t in b["traces"]]


class FakeClaude:
    """Answers Messages API requests from a script of replies. Each reply is a function of the request."""

    def __init__(self) -> None:
        self.requests: list[dict] = []
        self.headers: list[dict] = []
        self.replies: list[Callable[[dict], dict]] = []
        self.status = 200

    def say(self, text: str) -> None:
        self.replies.append(lambda req: _message([{"type": "text", "text": text}], "end_turn"))

    def call(self, name: str, tool_input: dict) -> None:
        n = len(self.replies)
        block = {"type": "tool_use", "id": f"toolu_{n}", "name": name, "input": tool_input}
        self.replies.append(lambda req: _message([block], "tool_use"))

    def __call__(self, request: httpx2.Request) -> httpx2.Response:
        body = json.loads(request.content)
        self.requests.append(body)
        self.headers.append({k.lower(): v for k, v in request.headers.items()})
        if self.status != 200:
            return httpx2.Response(
                self.status, json={"type": "error", "error": {"type": "api_error", "message": "boom"}}
            )
        reply = self.replies.pop(0) if self.replies else (lambda req: _message([], "end_turn"))
        return httpx2.Response(200, json=reply(body))


def _message(content: list[dict], stop_reason: str) -> dict:
    return {
        "id": "msg_1",
        "type": "message",
        "role": "assistant",
        "model": "claude-haiku-5-5",
        "content": content,
        "stop_reason": stop_reason,
        "stop_sequence": None,
        "usage": {"input_tokens": 1200, "output_tokens": 80},
    }


@pytest.fixture
def claude() -> FakeClaude:
    return FakeClaude()


@pytest.fixture
def client(claude: FakeClaude) -> anthropic.Anthropic:
    http = anthropic.DefaultHttpxClient(transport=httpx2.MockTransport(claude))
    return anthropic.Anthropic(api_key="x", http_client=http, max_retries=0)


@pytest.fixture
def rec() -> Recorder:
    return Recorder()


@pytest.fixture
def tw(rec: Recorder) -> Tracewell:
    return Tracewell(api_key="k", transport=rec, flush_interval_s=60)
