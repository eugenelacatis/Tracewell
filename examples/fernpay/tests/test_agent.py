import json

from fernpay.agent import FALLBACK_REPLY, UNAVAILABLE_REPLY, Fern
from fernpay.data import EMPLOYEES

DEV, SARA = EMPLOYEES["emp_dev"], EMPLOYEES["emp_sara"]


def spans_by_name(trace: dict) -> dict[str, list[dict]]:
    out: dict[str, list[dict]] = {}
    for s in trace["spans"]:
        out.setdefault(s["name"], []).append(s)
    return out


def test_happy_path_traces_every_step(client, tw, rec, claude):
    claude.call("lookup_transaction", {"query": "uber"})
    claude.call("search_policy", {"query": "merchant category blocked"})
    claude.say("Your admin blocked rideshare on your card. Ask them to turn it back on.")
    fern = Fern(client, tw)

    reply = fern.chat("s1", DEV, "Why was my Uber charge declined?")
    tw.flush()

    assert (
        reply.text.startswith("Your admin blocked rideshare") and reply.steps == 3 and not reply.hit_step_cap
    )
    [trace] = rec.traces()
    assert trace["traceId"] == reply.trace_id
    assert (trace["sessionId"], trace["userId"]) == ("s1", "emp_dev")
    assert trace["tags"] == ["fern-chat", "customer:lumen-labs"]
    spans = spans_by_name(trace)
    assert len(spans["anthropic.messages"]) == 3
    [lookup] = spans["lookup_transaction"]
    assert lookup["kind"] == "SPAN_KIND_TOOL" and lookup["metadata"]["input"] == {"query": "uber"}
    [turn] = spans["fern turn"]
    assert turn["metadata"] == {"model": "claude-haiku-5-5", "steps": 3, "hit_step_cap": False}
    assert all(g["parentSpanId"] == turn["spanId"] for g in spans["anthropic.messages"])
    # The tool result went back to Claude, in the same request as the tools and system prompt.
    second = claude.requests[1]
    assert second["messages"][-1]["content"][0]["type"] == "tool_result"
    assert [t["name"] for t in second["tools"]][0] == "lookup_transaction"
    assert "Dev Patel" in second["system"] and second["output_config"] == {"effort": "medium"}


def test_runaway_loop_stops_at_the_step_cap(client, tw, rec, claude):
    for _ in range(5):
        claude.call("lookup_transaction", {"query": "txn_9134"})
    fern = Fern(client, tw, max_steps=4)

    reply = fern.chat("s2", SARA, "Did my Marriott charge go through?")
    tw.flush()

    assert (reply.text, reply.steps, reply.hit_step_cap) == (FALLBACK_REPLY, 4, True)
    [trace] = rec.traces()
    spans = spans_by_name(trace)
    assert len(spans["anthropic.messages"]) == 4 and len(spans["lookup_transaction"]) == 4
    assert spans["fern turn"][0]["metadata"]["hit_step_cap"] is True


def test_tool_error_goes_back_to_claude_and_marks_the_span(client, tw, rec, claude):
    claude.call("lookup_transaction", {"query": "txn_9134"})  # Sara's, not Dev's
    claude.say("I couldn't find that charge on your card.")
    fern = Fern(client, tw)

    fern.chat("s3", DEV, "What about txn_9134?")
    tw.flush()

    result = claude.requests[1]["messages"][-1]["content"][0]
    assert result["is_error"] is True and result["content"].startswith("Error:")
    [span] = spans_by_name(rec.traces()[0])["lookup_transaction"]
    assert span["status"] == "STATUS_ERROR"


def test_conversation_history_carries_over(client, tw, claude):
    claude.say("Hi Dev!")
    claude.say("Still here.")
    fern = Fern(client, tw)

    fern.chat("s4", DEV, "hello")
    fern.chat("s4", DEV, "are you there?")

    roles = [m["role"] for m in claude.requests[1]["messages"]]
    assert roles == ["user", "assistant", "user"]


def test_api_error_gives_a_fallback_and_keeps_history_valid(client, tw, rec, claude):
    fern = Fern(client, tw)
    claude.status = 500

    reply = fern.chat("s5", DEV, "hello")
    assert (reply.text, reply.error) == (UNAVAILABLE_REPLY, True)

    claude.status = 200
    claude.say("Back now.")
    assert fern.chat("s5", DEV, "hello again").text == "Back now."
    assert [m["role"] for m in claude.requests[-1]["messages"]] == ["user"]  # the failed turn was dropped
    tw.flush()
    failed = spans_by_name(rec.traces()[0])["fern turn"][0]
    assert failed["status"] == "STATUS_ERROR"


def test_a_new_employee_on_the_same_session_starts_fresh(client, tw, claude):
    claude.say("one")
    claude.say("two")
    fern = Fern(client, tw)
    fern.chat("s6", DEV, "hello")
    fern.chat("s6", SARA, "hello")
    assert len(claude.requests[1]["messages"]) == 1 and "Sara Okafor" in claude.requests[1]["system"]


def test_prompt_recorded_in_the_trace_includes_tool_results(client, tw, rec, claude):
    claude.call("lookup_transaction", {"query": "uber"})
    claude.say("Declined: rideshare is blocked.")
    Fern(client, tw).chat("s7", DEV, "uber?")
    tw.flush()

    second = spans_by_name(rec.traces()[0])["anthropic.messages"][1]
    prompt = json.loads(second["generation"]["prompt"])
    assert "merchant_category_blocked" in json.dumps(prompt)


def test_sonnet_uses_server_side_fallbacks(client, tw, rec, claude):
    claude.say("Hi!")
    Fern(client, tw, model="claude-sonnet-5-5").chat("s8", DEV, "hello")
    tw.flush()

    assert claude.requests[0]["fallbacks"] == "default"
    assert claude.headers[0]["anthropic-beta"] == "server-side-fallback-2026-07-01"
    assert len(spans_by_name(rec.traces()[0])["anthropic.messages"]) == 1  # beta calls are traced too


def test_haiku_does_not_send_fallbacks(client, tw, claude):
    claude.say("Hi!")
    Fern(client, tw).chat("s9", DEV, "hello")
    assert "fallbacks" not in claude.requests[0] and "anthropic-beta" not in claude.headers[0]
