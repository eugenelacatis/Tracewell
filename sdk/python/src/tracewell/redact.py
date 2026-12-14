"""Mask sensitive values before a trace leaves the process.

Pattern matching only: it catches emails, US phone numbers, US SSNs and Luhn-valid card numbers.
It doesn't catch names, addresses, other secrets or values written in unusual ways.
"""

from __future__ import annotations

import json
import re
from collections import Counter
from typing import Any

# Not preceded by a letter or digit, so IDs like toolu_4155550142 are left alone. A literal \n, \r or
# \t before a number (JSON nested inside a string) still counts as a boundary.
_START = r"(?:(?<![A-Za-z0-9_])|(?<=\\[nrt]))"
_END = r"(?![A-Za-z0-9_])"

_EMAIL = re.compile(r"(?<![A-Za-z0-9._%+-])[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}")
_CARD = re.compile(_START + r"\d(?:[ -]?\d){12,18}" + _END)
_SSN = re.compile(_START + r"(?!000|666|9\d\d)\d{3}[- ](?!00)\d\d[- ](?!0000)\d{4}" + _END)
_PHONE = re.compile(
    r"(?:(?<![A-Za-z0-9_+])|(?<=\\[nrt]))(?:\+?1[-. ]?)?(?:\([2-9]\d\d\)|[2-9]\d\d)[-. ]?\d{3}[-. ]?\d{4}"
    + _END
)


def _luhn(digits: str) -> bool:
    total = 0
    for i, ch in enumerate(reversed(digits)):
        n = int(ch) * (2 if i % 2 else 1)
        total += n - 9 if n > 9 else n
    return total % 10 == 0


def redact_text(text: str, found: Counter[str]) -> str:
    """Return text with sensitive values masked, adding what was masked to found."""

    def card(match: re.Match[str]) -> str:
        digits = re.sub(r"[ -]", "", match[0])
        if not _luhn(digits):
            return match[0]
        found["credit_card"] += 1
        return f"**** {digits[-4:]}"

    def placeholder(kind: str) -> Any:
        def replace(_: re.Match[str]) -> str:
            found[kind] += 1
            return f"[redacted {kind}]"

        return replace

    if "@" in text:
        text = _EMAIL.sub(placeholder("email"), text)
    text = _CARD.sub(card, text)
    text = _SSN.sub(placeholder("ssn"), text)
    return _PHONE.sub(placeholder("phone"), text)


def redact_value(value: Any, found: Counter[str]) -> Any:
    """redact_text applied to every string in a JSON-like value. Dict keys are left as they are."""
    if isinstance(value, str):
        return redact_text(value, found)
    if isinstance(value, dict):
        return {k: redact_value(v, found) for k, v in value.items()}
    if isinstance(value, (list, tuple)):
        return [redact_value(v, found) for v in value]
    if value is None or isinstance(value, (bool, int, float)):
        return value
    text = str(value)  # the exporter would send str(value), so check that
    redacted = redact_text(text, found)
    return value if redacted == text else redacted


def redact_prompt(prompt: str, found: Counter[str]) -> str:
    """Redact a prompt. A JSON prompt is redacted string by string, so it stays valid JSON."""
    try:
        decoded = json.loads(prompt)
    except ValueError:
        decoded = None
    if not isinstance(decoded, (dict, list)):
        return redact_text(prompt, found)
    before = found.total()
    redacted = redact_value(decoded, found)
    return prompt if found.total() == before else json.dumps(redacted)
