package model

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestEnum(t *testing.T) {
	cases := []struct{ in, prefix, want string }{
		{"GENERATION", "SPAN_KIND_", "GENERATION"},
		{"SPAN_KIND_GENERATION", "SPAN_KIND_", "GENERATION"},
		{"OK", "STATUS_", "OK"},
		{"STATUS_ERROR", "STATUS_", "ERROR"},
		{"", "STATUS_", "UNSPECIFIED"},
		{"STATUS_UNSPECIFIED", "STATUS_", "UNSPECIFIED"},
	}
	for _, c := range cases {
		if got := Enum(c.in, c.prefix); got != c.want {
			t.Errorf("Enum(%q, %q) = %q, want %q", c.in, c.prefix, got, c.want)
		}
	}
}

func TestToSpanGenerationNull(t *testing.T) {
	s := SpanRow{SpanID: "a", Kind: "SPAN", Model: "ignored"}.ToSpan()
	if s.Generation != nil {
		t.Fatalf("generation should be nil for kind SPAN, got %+v", s.Generation)
	}
	b, _ := json.Marshal(s)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if v, ok := m["generation"]; !ok || v != nil {
		t.Fatalf(`want "generation": null in JSON, got %s`, b)
	}
	if string(s.Metadata) != "{}" {
		t.Fatalf("empty metadata should be {}, got %s", s.Metadata)
	}
}

func TestToSpanGeneration(t *testing.T) {
	s := SpanRow{
		Kind: "GENERATION", Status: "OK", Model: "gpt-4o-mini",
		Params: `{"temperature":0.2}`, PromptTokens: 9, CompletionTokens: 3, TotalTokens: 12,
	}.ToSpan()
	if s.Generation == nil {
		t.Fatal("generation should be set for kind GENERATION")
	}
	if s.Generation.Model != "gpt-4o-mini" || s.Generation.Usage.TotalTokens != 12 {
		t.Fatalf("unexpected generation %+v", s.Generation)
	}
	if string(s.Generation.Params) != `{"temperature":0.2}` {
		t.Fatalf("params not passed through: %s", s.Generation.Params)
	}
}

func TestJSONObjectMalformed(t *testing.T) {
	if got := string(JSONObject("{not json")); got != "{}" {
		t.Fatalf("got %s", got)
	}
}

func TestTimeJSON(t *testing.T) {
	ts := time.Date(2026, 10, 26, 17, 4, 6, 200000000, time.UTC)
	b, _ := json.Marshal(Time(ts))
	if string(b) != `"2026-10-26T17:04:06.2Z"` {
		t.Fatalf("got %s", b)
	}
}

func TestValidateAlertRule(t *testing.T) {
	valid := AlertRule{
		Name:            "cost spike",
		Metric:          "cost_usd",
		Threshold:       0,
		WindowSeconds:   60,
		CooldownSeconds: 60,
		Channel:         "slack",
		Target:          "https://hooks.slack.com/services/T00/B00/XX",
		Enabled:         true,
	}
	if err := ValidateAlertRule(valid); err != nil {
		t.Fatalf("expected valid rule (including threshold 0), got %v", err)
	}

	bad := []struct {
		mutate func(*AlertRule)
		field  string
	}{
		{func(r *AlertRule) { r.Name = "  " }, "name"},
		{func(r *AlertRule) { r.Metric = "cpu" }, "metric"},
		{func(r *AlertRule) { r.Threshold = -0.1 }, "threshold"},
		{func(r *AlertRule) { r.Metric = "error_rate"; r.Threshold = 1.5 }, "threshold"},
		{func(r *AlertRule) { r.WindowSeconds = 5 }, "windowSeconds"},
		{func(r *AlertRule) { r.WindowSeconds = 4000; r.CooldownSeconds = 4000 }, "windowSeconds"},
		{func(r *AlertRule) { r.CooldownSeconds = 30 }, "cooldownSeconds"},
		{func(r *AlertRule) { r.Channel = "email" }, "channel"},
		{func(r *AlertRule) { r.Target = "http://insecure.example.com/hook" }, "target"},
		{func(r *AlertRule) { r.Channel = "log"; r.Target = "https://example.com" }, "target"},
	}
	for _, tc := range bad {
		cp := valid
		tc.mutate(&cp)
		err := ValidateAlertRule(cp)
		if err == nil || !strings.Contains(err.Error(), tc.field) {
			t.Errorf("want error mentioning %q, got %v", tc.field, err)
		}
	}
}
