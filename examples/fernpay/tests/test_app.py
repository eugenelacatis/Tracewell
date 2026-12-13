from fastapi.testclient import TestClient

from fernpay.agent import Fern
from fernpay.app import create_app


def make(client, tw, dashboard_url=""):
    return TestClient(create_app(Fern(client, tw), dashboard_url))


def test_page_and_api(client, tw, claude):
    app = make(client, tw, "https://app.tracewell.example/")
    assert app.get("/").status_code == 200 and "Fern" in app.get("/").text
    assert app.get("/healthz").json() == {"status": "ok"}
    assert app.get("/api/config").json() == {"dashboard_url": "https://app.tracewell.example"}
    assert len(app.get("/api/employees").json()) == 12

    account = app.get("/api/employees/emp_dev/account").json()
    assert account["card"].endswith("5399") and "4000381764265399" not in str(account)  # the page masks it
    assert any(t["merchant"] == "Uber" and t["status"] == "declined" for t in account["transactions"])

    claude.say("Hello!")
    r = app.post("/api/chat", json={"employee_id": "emp_dev", "message": "hi"}).json()
    assert r["reply"] == "Hello!" and r["session_id"].startswith("fern-") and len(r["trace_id"]) == 32


def test_bad_requests(client, tw):
    app = make(client, tw)
    assert app.get("/api/employees/emp_nobody/account").status_code == 404
    assert app.post("/api/chat", json={"employee_id": "emp_nobody", "message": "hi"}).status_code == 404
    assert app.post("/api/chat", json={"employee_id": "emp_dev", "message": ""}).status_code == 422
    assert app.post("/api/chat", json={"employee_id": "emp_dev", "message": "x" * 2001}).status_code == 422
