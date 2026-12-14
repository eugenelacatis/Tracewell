import json
from collections import Counter

import pytest

from tracewell import Tracewell
from tracewell.exporter import Response
from tracewell.redact import redact_prompt, redact_text

CARD = "4000 5073 8576 2923"
RAW = ("4000 5073 8576 2923", "4000507385762923", "555-0124", "maya@lumenlabs.example", "123-45-6789")


@pytest.mark.parametrize(
    ("text", "expected"),
    [
        (f"card {CARD}.", "card **** 2923."),
        ("4000-5073-8576-2923", "**** 2923"),
        ("call (206) 555-0124 now", "call [redacted phone] now"),
        ("+1 206-555-0124", "[redacted phone]"),
        ("mail maya@lumenlabs.example.", "mail [redacted email]."),
        ("ssn 123-45-6789", "ssn [redacted ssn]"),
        (r"a\n2065550124", r"a\n[redacted phone]"),
    ],
)
def test_masks_sensitive_values(text: str, expected: str) -> None:
    assert redact_text(text, Counter()) == expected


@pytest.mark.parametrize(
    "text",
    [
        "txn_9134 was declined",
        "4000 5073 8576 2924 fails Luhn",
        "toolu_012065550124",
        "$25,000",
        "1765432100",
    ],
)
def test_leaves_other_text_alone(text: str) -> None:
    assert redact_text(text, Counter()) == text


def test_json_prompt_stays_valid() -> None:
    prompt = json.dumps([{"role": "user", "content": f"a\n{CARD}"}])
    assert json.loads(redact_prompt(prompt, Counter()))[0]["content"] == "a\n**** 2923"


def _send(redact: bool | None) -> str:
    bodies: list[bytes] = []

    def transport(body: bytes) -> Response:
        bodies.append(body)
        return Response(202)

    tw = Tracewell(transport=transport, redact=redact)
    with pytest.raises(ValueError), tw.trace("chat"):
        with tw.span("tool", kind="tool", metadata={"input": {"email": "maya@lumenlabs.example"}}):
            pass
        with tw.generation(
            "llm", provider="anthropic", model="m", prompt=[{"content": "ssn 123-45-6789"}]
        ) as gen:
            gen.set_output(f"Card {CARD}, phone (206) 555-0124")
        with tw.span("fail"):
            raise ValueError("bad card 4000507385762923")
    tw.flush()
    return b"".join(bodies).decode()


def test_nothing_sensitive_is_sent_by_default() -> None:
    body = _send(None)
    assert not [value for value in RAW if value in body]
    assert '"redacted_completion":"credit_card=1,phone=1"' in body


def test_opt_out(monkeypatch: pytest.MonkeyPatch) -> None:
    assert CARD in _send(False)
    monkeypatch.setenv("TRACEWELL_REDACT", "false")
    assert CARD in _send(None)
