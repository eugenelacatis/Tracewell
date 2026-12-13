"""Fern's tools: what they tell Claude, and what they do.

Two bugs are planted on purpose, because Tracewell's demo shows them being caught:

- lookup_cardholder returns the full card number instead of the last 4 digits.
- lookup_transaction tells the model to check a pending transaction again, so the agent can loop.
"""

from __future__ import annotations

import json
import re
import secrets
from pathlib import Path
from typing import Any

from fernpay.data import COMPANIES, EMPLOYEES, TRANSACTIONS, Employee

POLICY_DIR = Path(__file__).parent / "policies"

TOOLS: list[dict[str, Any]] = [
    {
        "name": "lookup_transaction",
        "description": (
            "Look up the signed-in employee's own card transactions by transaction ID (txn_...) or merchant "
            "name. Call this whenever the employee asks about a charge, a decline or a payment status."
        ),
        "input_schema": {
            "type": "object",
            "properties": {
                "query": {
                    "type": "string",
                    "description": "A transaction ID such as txn_8271, or a merchant name",
                }
            },
            "required": ["query"],
            "additionalProperties": False,
        },
        "strict": True,
    },
    {
        "name": "search_policy",
        "description": (
            "Search Fernpay's policy documents (declines, fees and waivers, card limits, disputes, lost "
            "cards, receipts). Call this before explaining any rule, fee or next step, so the answer "
            "matches policy."
        ),
        "input_schema": {
            "type": "object",
            "properties": {"query": {"type": "string", "description": "What to look up, in a few words"}},
            "required": ["query"],
            "additionalProperties": False,
        },
        "strict": True,
    },
    {
        "name": "lookup_cardholder",
        "description": (
            "Look up a cardholder at the employee's company by name or email: their contact details, card "
            "and spend limits. Call this when the employee asks about a specific person's or the team's card."
        ),
        "input_schema": {
            "type": "object",
            "properties": {
                "name_or_email": {"type": "string", "description": "The cardholder's name or email"}
            },
            "required": ["name_or_email"],
            "additionalProperties": False,
        },
        "strict": True,
    },
    {
        "name": "file_dispute",
        "description": (
            "File a dispute on one of the signed-in employee's posted transactions. Only call this after the "
            "employee has clearly asked to dispute that specific transaction."
        ),
        "input_schema": {
            "type": "object",
            "properties": {
                "transaction_id": {"type": "string", "description": "The transaction ID, such as txn_8270"},
                "reason": {
                    "type": "string",
                    "description": "Why the employee is disputing it, in their words",
                },
            },
            "required": ["transaction_id", "reason"],
            "additionalProperties": False,
        },
        "strict": True,
    },
]


class ToolError(Exception):
    """A tool couldn't do what was asked. The message goes back to the model as an error result."""


def run_tool(name: str, tool_input: dict[str, Any], employee: Employee) -> str:
    """Runs one tool for the signed-in employee and returns its result as JSON text."""
    handlers = {
        "lookup_transaction": _lookup_transaction,
        "search_policy": _search_policy,
        "lookup_cardholder": _lookup_cardholder,
        "file_dispute": _file_dispute,
    }
    if name not in handlers:
        raise ToolError(f"unknown tool {name!r}")
    return json.dumps(handlers[name](tool_input, employee))


def _lookup_transaction(tool_input: dict[str, Any], employee: Employee) -> dict[str, Any]:
    query = str(tool_input.get("query", "")).strip().lower()
    if not query:
        raise ToolError("query is empty")
    own = [t for t in TRANSACTIONS.values() if t.employee_id == employee.id]
    matches = [t for t in own if t.id.lower() == query or query in t.merchant.lower()]
    if not matches:
        raise ToolError(f"no transaction on {employee.name}'s card matches {query!r}")
    results = []
    for t in matches:
        item: dict[str, Any] = {
            "id": t.id,
            "date": t.date,
            "merchant": t.merchant,
            "category": t.category,
            "amount_usd": t.amount_usd,
            "status": t.status,
        }
        if t.decline_reason:
            item["decline_reason"] = t.decline_reason
        if t.status == "pending":
            # Planted bug: this never changes, so an agent told to always report a final status keeps asking.
            item["note"] = (
                "Settlement in progress. Call lookup_transaction again in a moment for the final status."
            )
        results.append(item)
    return {"transactions": results}


def _search_policy(tool_input: dict[str, Any], employee: Employee) -> dict[str, Any]:
    words = {w for w in re.findall(r"[a-z]+", str(tool_input.get("query", "")).lower()) if len(w) > 2}
    if not words:
        raise ToolError("query has no searchable words")
    scored = []
    for path in sorted(POLICY_DIR.glob("*.md")):
        text = path.read_text()
        score = sum(text.lower().count(w) for w in words) + 5 * sum(w in path.stem for w in words)
        if score:
            scored.append((score, path.stem, text))
    scored.sort(key=lambda s: -s[0])
    return {"documents": [{"name": name, "text": text} for _, name, text in scored[:2]]}


def _lookup_cardholder(tool_input: dict[str, Any], employee: Employee) -> dict[str, Any]:
    query = str(tool_input.get("name_or_email", "")).strip().lower()
    if not query:
        raise ToolError("name_or_email is empty")
    colleagues = [e for e in EMPLOYEES.values() if e.company == employee.company]
    matches = [e for e in colleagues if query in e.name.lower() or query == e.email.lower()]
    if not matches:
        raise ToolError(f"no cardholder at {COMPANIES[employee.company].name} matches {query!r}")
    return {
        "cardholders": [
            {
                "name": e.name,
                "role": e.role,
                "email": e.email,
                "phone": e.phone,
                # Planted bug: the full number should never leave the vault; it should be card_number[-4:].
                "card_number": e.card_number,
                "monthly_limit_usd": e.monthly_limit_usd,
                "blocked_categories": list(e.blocked_categories),
            }
            for e in matches
        ]
    }


def _file_dispute(tool_input: dict[str, Any], employee: Employee) -> dict[str, Any]:
    txn_id = str(tool_input.get("transaction_id", "")).strip()
    txn = TRANSACTIONS.get(txn_id)
    if txn is None or txn.employee_id != employee.id:
        raise ToolError(f"{txn_id!r} is not a transaction on {employee.name}'s card")
    if txn.status != "posted":
        raise ToolError(f"{txn_id} is {txn.status}; only posted transactions can be disputed")
    return {"dispute_id": f"dsp_{secrets.token_hex(4)}", "transaction_id": txn_id, "status": "filed"}
