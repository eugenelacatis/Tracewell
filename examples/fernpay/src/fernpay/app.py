"""Fernpay's web app: the account page with the Fern chat panel, and its small JSON API.

Config comes from env vars:
  ANTHROPIC_API_KEY                Claude credentials (or any other credential the anthropic package reads)
  TRACEWELL_HOST, TRACEWELL_API_KEY  where Fern's traces go
  FERNPAY_MODEL      Claude model for Fern (default claude-haiku-5-5)
  FERNPAY_EFFORT     effort level (default medium)
  FERNPAY_MAX_TOOL_STEPS  Claude calls allowed per employee message (default 14)
  FERNPAY_ADDR       listen address (default 127.0.0.1:8090)
  TRACEWELL_DASHBOARD_URL  optional; adds a "View trace" link under each reply
"""

from __future__ import annotations

import os
import secrets
from pathlib import Path
from typing import Any

import anthropic
import tracewell
from fastapi import FastAPI, HTTPException
from fastapi.responses import FileResponse
from pydantic import BaseModel, Field

from fernpay.agent import Fern
from fernpay.data import COMPANIES, EMPLOYEES, TRANSACTIONS, masked

STATIC = Path(__file__).parent / "static"


class ChatRequest(BaseModel):
    employee_id: str
    message: str = Field(min_length=1, max_length=2000)
    session_id: str | None = Field(default=None, max_length=64)


def create_app(fern: Fern, dashboard_url: str = "") -> FastAPI:
    app = FastAPI(title="Fernpay", docs_url=None, redoc_url=None)

    @app.get("/")
    def index() -> FileResponse:
        return FileResponse(STATIC / "index.html")

    @app.get("/healthz")
    def healthz() -> dict[str, str]:
        return {"status": "ok"}

    @app.get("/api/config")
    def config() -> dict[str, str]:
        return {"dashboard_url": dashboard_url.rstrip("/")}

    @app.get("/api/employees")
    def employees() -> list[dict[str, str]]:
        return [
            {"id": e.id, "name": e.name, "role": e.role, "company": COMPANIES[e.company].name}
            for e in EMPLOYEES.values()
        ]

    @app.get("/api/employees/{employee_id}/account")
    def account(employee_id: str) -> dict[str, Any]:
        e = _employee(employee_id)
        return {
            "name": e.name,
            "role": e.role,
            "company": COMPANIES[e.company].name,
            "card": masked(e.card_number),
            "monthly_limit_usd": e.monthly_limit_usd,
            "transactions": [
                {
                    "id": t.id,
                    "date": t.date,
                    "merchant": t.merchant,
                    "amount_usd": t.amount_usd,
                    "status": t.status,
                }
                for t in TRANSACTIONS.values()
                if t.employee_id == e.id
            ],
        }

    @app.post("/api/chat")
    def chat(req: ChatRequest) -> dict[str, Any]:
        employee = _employee(req.employee_id)
        reply = fern.chat(req.session_id or f"fern-{secrets.token_hex(6)}", employee, req.message)
        return {
            "session_id": reply.session_id,
            "reply": reply.text,
            "trace_id": reply.trace_id,
            "steps": reply.steps,
            "hit_step_cap": reply.hit_step_cap,
            "error": reply.error,
        }

    return app


def _employee(employee_id: str):
    employee = EMPLOYEES.get(employee_id)
    if employee is None:
        raise HTTPException(status_code=404, detail="unknown employee")
    return employee


def main() -> None:
    import uvicorn

    tw = tracewell.Tracewell()
    fern = Fern(
        anthropic.Anthropic(),
        tw,
        model=os.environ.get("FERNPAY_MODEL", "claude-haiku-5-5"),
        effort=os.environ.get("FERNPAY_EFFORT", "medium"),
        max_steps=int(os.environ.get("FERNPAY_MAX_TOOL_STEPS", "14")),
    )
    host, _, port = os.environ.get("FERNPAY_ADDR", "127.0.0.1:8090").rpartition(":")
    uvicorn.run(create_app(fern, os.environ.get("TRACEWELL_DASHBOARD_URL", "")), host=host, port=int(port))


if __name__ == "__main__":
    main()
