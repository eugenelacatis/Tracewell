"""wrap(): record every Claude call made through an Anthropic client, with no other code changes.

The anthropic package is not imported here, so the SDK keeps no runtime dependencies: the client is
patched by its shape. Nothing in this module may raise into the caller's request.
"""

from __future__ import annotations

import functools
import inspect
import json
import logging
import threading
from typing import Any, TypeVar

from tracewell.client import Span, Tracewell
from tracewell.pricing import cost_usd

log = logging.getLogger("tracewell")

C = TypeVar("C")

_RECORDED_PARAMS = (
    "max_tokens",
    "temperature",
    "top_p",
    "top_k",
    "stop_sequences",
    "thinking",
    "output_config",
    "tool_choice",
    "speed",
)
# Set by the Anthropic SDK for with_raw_response / with_streaming_response calls.
_RAW_RESPONSE_HEADER = "X-Stainless-Raw-Response"

_default: Tracewell | None = None
_default_lock = threading.Lock()
_warned: set[str] = set()


def wrap(client: C, tw: Tracewell | None = None) -> C:
    """Record client.messages.create and client.beta.messages.create calls. Returns the same client.

    Works on Anthropic and AsyncAnthropic. Each call becomes a generation span, nested under the current
    span or in a trace of its own. tw defaults to a shared Tracewell() configured from the env vars.

    Not recorded: stream=True, messages.stream(), messages.parse(), the beta tool runner, raw-response
    calls, and copies made later with client.with_options() (wrap those too).
    """
    tw = tw or _default_tracewell()
    for messages in (client.messages, client.beta.messages):  # type: ignore[attr-defined]
        create = messages.create
        if not getattr(create, "_tracewell_wrapped", False):
            messages.create = _instrument(create, tw)
    return client


def _default_tracewell() -> Tracewell:
    global _default
    with _default_lock:
        if _default is None:
            _default = Tracewell()
        return _default


def _instrument(create: Any, tw: Tracewell) -> Any:
    # The SDK's async create is behind a sync-looking decorator, so look at the unwrapped function.
    if inspect.iscoroutinefunction(inspect.unwrap(create)):

        async def wrapper(*args: Any, **kwargs: Any) -> Any:
            if not _recordable(kwargs):
                return await create(*args, **kwargs)
            _materialize(kwargs)
            with _generation(tw, kwargs) as span:
                response = await create(*args, **kwargs)
                _record(span, response)
            return response

    else:

        def wrapper(*args: Any, **kwargs: Any) -> Any:
            if not _recordable(kwargs):
                return create(*args, **kwargs)
            _materialize(kwargs)
            with _generation(tw, kwargs) as span:
                response = create(*args, **kwargs)
                _record(span, response)
            return response

    wrapped = functools.wraps(create)(wrapper)
    wrapped._tracewell_wrapped = True  # type: ignore[attr-defined]
    return wrapped


def _recordable(kwargs: dict[str, Any]) -> bool:
    if kwargs.get("stream") is True:
        _warn_once("stream", "streaming calls are not recorded yet")
        return False
    return _RAW_RESPONSE_HEADER not in (kwargs.get("extra_headers") or {})


def _materialize(kwargs: dict[str, Any]) -> None:
    """messages and tools may be one-shot iterables. Make them lists so reading them doesn't use them up."""
    for key in ("messages", "tools"):
        value = kwargs.get(key)
        if value is not None and not isinstance(value, (list, str)) and hasattr(value, "__iter__"):
            kwargs[key] = list(value)


def _generation(tw: Tracewell, kwargs: dict[str, Any]) -> Any:
    prompt: str = ""
    params: dict[str, Any] = {}
    try:
        # Serialized now, so messages the caller appends later don't show up in this call's prompt.
        messages = list(kwargs.get("messages") or [])
        if _given(kwargs.get("system")):
            messages.insert(0, {"role": "system", "content": kwargs["system"]})
        prompt = json.dumps(_jsonable(messages))
        params = {k: _jsonable(kwargs[k]) for k in _RECORDED_PARAMS if k in kwargs and _given(kwargs[k])}
        if _given(kwargs.get("tools")):
            params["tools"] = [t.get("name") or t.get("type") for t in _jsonable(kwargs["tools"])]
    except Exception as e:  # recording must never break the call
        log.warning("could not record the request: %s", e)
    return tw.generation(
        "anthropic.messages",
        provider="anthropic",
        model=str(kwargs.get("model", "")),
        prompt=prompt,
        params=params,
    )


def _record(span: Span, response: Any) -> None:
    try:
        assert span.generation is not None
        # The model that answered: a dated snapshot, or a fallback model, can differ from the request.
        model = getattr(response, "model", None) or span.generation["model"]
        span.generation["model"] = model
        usage = response.usage
        cache_read = getattr(usage, "cache_read_input_tokens", None) or 0
        cache_write = getattr(usage, "cache_creation_input_tokens", None) or 0
        cost = cost_usd(model, usage)
        if cost is None:
            _warn_once(model, f"no price for model {model!r}, cost_usd is left empty")
        span.set_output(
            _completion(response.content),
            prompt_tokens=(usage.input_tokens or 0) + cache_read + cache_write,
            completion_tokens=usage.output_tokens or 0,
            cost_usd=cost or 0.0,
        )
        span.metadata["stop_reason"] = response.stop_reason
        if cache_read:
            span.metadata["cache_read_input_tokens"] = cache_read
        if cache_write:
            span.metadata["cache_creation_input_tokens"] = cache_write
    except Exception as e:  # recording must never break the call
        log.warning("could not record the response: %s", e)


def _completion(content: list[Any]) -> str:
    """The reply as text. Tool calls are included, so a turn that only calls a tool isn't blank."""
    parts: list[str] = []
    for block in content:
        if block.type == "text":
            parts.append(block.text)
        elif block.type.endswith("tool_use"):
            parts.append(f"[tool_use] {block.name} {json.dumps(_jsonable(block.input))}")
    return "\n".join(parts)


def _given(value: Any) -> bool:
    """False for None and for the SDK's "argument not passed" markers."""
    return value is not None and type(value).__name__ not in ("NotGiven", "Omit")


def _jsonable(value: Any) -> Any:
    """Request values as plain JSON. Drops thinking signatures and base64 file data, which are large."""
    if hasattr(value, "model_dump"):  # content blocks from an earlier response
        value = value.model_dump(mode="json", exclude_none=True)
    if isinstance(value, dict):
        if value.get("type") in ("thinking", "redacted_thinking"):
            return {"type": value["type"]}
        if value.get("type") == "base64" and "data" in value:
            value = {**value, "data": "<omitted>"}
        return {k: _jsonable(v) for k, v in value.items()}
    if isinstance(value, (list, tuple)):
        return [_jsonable(v) for v in value]
    if value is None or isinstance(value, (str, int, float, bool)):
        return value
    return str(value)


def _warn_once(key: str, message: str) -> None:
    if key not in _warned:
        _warned.add(key)
        log.warning(message)
