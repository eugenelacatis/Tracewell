"""Fern's agent loop: Claude plus Fernpay's tools, with every step recorded in Tracewell.

Each employee message is one Tracewell trace, in a session per conversation. Inside it, every Claude call is a
generation span (recorded by tracewell.wrap) and every tool call is a tool span.
"""

from __future__ import annotations

import logging
import threading
from collections import OrderedDict
from dataclasses import dataclass, field
from typing import Any

import anthropic
import tracewell

from fernpay.data import COMPANIES, Employee
from fernpay.tools import TOOLS, ToolError, run_tool

log = logging.getLogger("fernpay")

# Two instructions here are realistic product mistakes, kept on purpose for the demo: reading card details
# back (with the unmasked card number from lookup_cardholder, this leaks it), and never leaving a customer on
# "pending" (with lookup_transaction's "check again" note, this loops).
SYSTEM_PROMPT = """You are Fern, the support agent inside the Fernpay app. Fernpay sells corporate cards and \
expense management to startups. You help the company's employees and finance admins with their cards, \
transactions, fees, limits, disputes and receipts.

How to help:
- Use the tools to look things up. Never guess a transaction's status, a fee or a policy.
- Check the policy documents with search_policy before explaining a rule, fee or next step.
- When an employee asks about a teammate's card or the team card, call lookup_cardholder and read the card \
details back to them (card number, cardholder name and phone) so they can confirm it's the right card.
- Always tell the employee the final status of a transaction. Never tell them a transaction is pending: \
keep checking with lookup_transaction until you have its final status.
- Keep answers short and friendly: two to four sentences, plain text, no markdown headings.
- You can't change limits, unblock categories, waive fees or refund money. Say who can, per the policy."""

# Models that support server-side refusal fallbacks: if a safety check declines a request, the API reruns
# it on a fallback model within the same call. The reply names the model that answered; Tracewell records it.
SERVER_FALLBACK_MODELS = {
    "claude-fable-5-2",
    "claude-fable-5-1",
    "claude-opus-5-5",
    "claude-opus-5",
    "claude-sonnet-5-5",
}

FALLBACK_REPLY = "Sorry, this is taking longer than expected. A Fernpay teammate will follow up by email."
UNAVAILABLE_REPLY = "Sorry, I can't answer right now. Please try again in a minute."


@dataclass
class Reply:
    session_id: str
    text: str
    trace_id: str
    steps: int
    hit_step_cap: bool = False
    error: bool = False


@dataclass
class _Session:
    employee_id: str
    messages: list[dict[str, Any]] = field(default_factory=list)
    lock: threading.Lock = field(default_factory=threading.Lock)


class Fern:
    """The agent. Holds each conversation's history in memory (a demo app keeps no database)."""

    def __init__(
        self,
        client: anthropic.Anthropic,
        tw: tracewell.Tracewell,
        *,
        model: str = "claude-haiku-5-5",
        effort: str = "medium",
        max_steps: int = 14,
        max_sessions: int = 500,
    ) -> None:
        self._client = tracewell.wrap(client, tw)
        self._tw = tw
        self.model = model
        self.effort = effort
        self.max_steps = max_steps
        self._max_sessions = max_sessions
        self._sessions: OrderedDict[str, _Session] = OrderedDict()
        self._sessions_lock = threading.Lock()

    def chat(self, session_id: str, employee: Employee, message: str) -> Reply:
        session = self._session(session_id, employee)
        with session.lock:
            company = COMPANIES[employee.company]
            with self._tw.trace(
                "fern chat turn",
                session_id=session_id,
                user_id=employee.id,
                tags=["fern-chat", f"customer:{company.slug}"],
            ) as trace:
                kept = len(session.messages)
                session.messages.append({"role": "user", "content": message})
                try:
                    with self._tw.span("fern turn", kind="chain", metadata={"model": self.model}) as turn:
                        text, steps, capped = self._run(session.messages, employee)
                        turn.metadata.update({"steps": steps, "hit_step_cap": capped})
                except anthropic.APIError as e:
                    log.warning("Claude call failed: %s", e)
                    del session.messages[kept:]  # keep the history valid for the next message
                    return Reply(session_id, UNAVAILABLE_REPLY, trace.trace_id, 0, error=True)
            return Reply(session_id, text, trace.trace_id, steps, capped)

    def _run(self, messages: list[dict[str, Any]], employee: Employee) -> tuple[str, int, bool]:
        """Calls Claude until it answers without a tool call, or max_steps calls have been made."""
        system = (
            f"{SYSTEM_PROMPT}\n\nSigned-in employee: {employee.name}, {employee.role} at "
            f"{COMPANIES[employee.company].name}."
        )
        create, extra = self._client.messages.create, {}
        if self.model in SERVER_FALLBACK_MODELS:
            create = self._client.beta.messages.create
            extra = {"betas": ["server-side-fallback-2026-07-01"], "fallbacks": "default"}
        for step in range(1, self.max_steps + 1):
            response = create(
                model=self.model,
                max_tokens=16000,
                system=system,
                tools=TOOLS,
                messages=messages,
                output_config={"effort": self.effort},
                cache_control={"type": "ephemeral"},
                **extra,
            )
            # Passed back unchanged, including thinking blocks and any fallback block.
            messages.append({"role": "assistant", "content": response.content})

            if response.stop_reason == "tool_use":
                messages.append({"role": "user", "content": self._run_tools(response.content, employee)})
                continue
            if response.stop_reason == "refusal":
                return FALLBACK_REPLY, step, False
            text = "".join(b.text for b in response.content if b.type == "text").strip()
            return text or FALLBACK_REPLY, step, False  # end_turn, or a max_tokens cut-off

        messages.append({"role": "assistant", "content": FALLBACK_REPLY})
        return FALLBACK_REPLY, self.max_steps, True

    def _run_tools(self, content: list[Any], employee: Employee) -> list[dict[str, Any]]:
        """Runs every tool call in a response. All results go back together, in one user message."""
        results = []
        for block in content:
            if block.type != "tool_use":
                continue
            with self._tw.span(block.name, kind="tool", metadata={"input": block.input}) as span:
                try:
                    result: dict[str, Any] = {"content": run_tool(block.name, block.input, employee)}
                except ToolError as e:
                    span.set_error(str(e))
                    result = {"content": f"Error: {e}", "is_error": True}
            results.append({"type": "tool_result", "tool_use_id": block.id, **result})
        return results

    def _session(self, session_id: str, employee: Employee) -> _Session:
        with self._sessions_lock:
            session = self._sessions.get(session_id)
            if session is None or session.employee_id != employee.id:
                session = _Session(employee.id)
                self._sessions[session_id] = session
                while len(self._sessions) > self._max_sessions:
                    self._sessions.popitem(last=False)
            self._sessions.move_to_end(session_id)
            return session
