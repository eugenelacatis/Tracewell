"""Claude list prices, used to fill in cost_usd for calls recorded by wrap().

USD per million tokens, from https://platform.claude.com/docs/en/about-claude/pricing
(checked 2026-12-13). Update this table when prices change or a model is added.
"""

from __future__ import annotations

import re
from dataclasses import dataclass
from typing import Any


@dataclass(frozen=True)
class Price:
    input: float
    output: float
    cache_write_5m: float
    cache_write_1h: float
    cache_read: float


_FABLE_5_2 = Price(8, 40, 10, 16, 0.20)
_FABLE_5_1 = Price(10, 50, 12.50, 20, 0.25)
_FABLE_5 = Price(10, 50, 12.50, 20, 1)
_OPUS = Price(5, 25, 6.25, 10, 0.50)
_SONNET_4 = Price(3, 15, 3.75, 6, 0.30)

PRICES: dict[str, Price] = {
    "claude-fable-5-2": _FABLE_5_2,
    "claude-mythos-5-2": _FABLE_5_2,
    "claude-fable-5-1": _FABLE_5_1,
    "claude-mythos-5-1": _FABLE_5_1,
    "claude-fable-5": _FABLE_5,
    "claude-mythos-5": _FABLE_5,
    "claude-opus-5-5": Price(4, 20, 5, 8, 0.20),
    "claude-opus-5": _OPUS,
    "claude-opus-4-8": _OPUS,
    "claude-opus-4-7": _OPUS,
    "claude-opus-4-6": _OPUS,
    "claude-opus-4-5": _OPUS,
    "claude-sonnet-5-5": Price(2, 10, 2.50, 4, 0.10),
    "claude-sonnet-5": Price(2, 10, 2.50, 4, 0.20),
    "claude-sonnet-4-6": _SONNET_4,
    "claude-sonnet-4-5": _SONNET_4,
    "claude-haiku-5-5": Price(0.10, 0.50, 0.125, 0.20, 0.01),
    "claude-haiku-4-5": Price(1, 5, 1.25, 2, 0.10),
}

# Haiku 5.5 charges more for a whole request whose prompt (cached tokens included) is over 100k tokens.
_HAIKU_5_5_LONG = Price(0.50, 2.50, 0.625, 1, 0.05)
_HAIKU_5_5_LONG_OVER = 100_000

_FAST_MODE_MODELS = {"claude-fable-5-2", "claude-mythos-5-2", "claude-opus-5-5", "claude-opus-5"}
_SNAPSHOT = re.compile(r"-\d{8}$")  # claude-haiku-4-5-20251001 is priced as claude-haiku-4-5


def cost_usd(model: str, usage: Any) -> float | None:
    """Cost of one Messages API response, or None if the model isn't in the table.

    usage is the response's usage object. Server tool fees (web search) are not included.
    """
    name = _SNAPSHOT.sub("", model)
    price = PRICES.get(name)
    if price is None:
        return None

    input_tokens = usage.input_tokens or 0
    cache_read = getattr(usage, "cache_read_input_tokens", None) or 0
    cache_write = getattr(usage, "cache_creation_input_tokens", None) or 0
    by_ttl = getattr(usage, "cache_creation", None)
    write_1h = (getattr(by_ttl, "ephemeral_1h_input_tokens", None) or 0) if by_ttl else 0

    if name == "claude-haiku-5-5" and input_tokens + cache_read + cache_write > _HAIKU_5_5_LONG_OVER:
        price = _HAIKU_5_5_LONG

    total = (
        input_tokens * price.input
        + (usage.output_tokens or 0) * price.output
        + (cache_write - write_1h) * price.cache_write_5m
        + write_1h * price.cache_write_1h
        + cache_read * price.cache_read
    ) / 1_000_000

    if name in _FAST_MODE_MODELS and getattr(usage, "speed", None) == "fast":
        total *= 2
    if getattr(usage, "inference_geo", None) == "us":
        total *= 1.1
    return total
