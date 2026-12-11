package provider

import (
	"net/http"
	"testing"
	"time"
)

func TestClassify(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		want   Class
	}{
		{429, `{"error":{"message":"Rate limit exceeded"}}`, ClassRateLimited},
		{401, `{"error":{"message":"No auth credentials found","code":401}}`, ClassAuth},
		{403, ``, ClassAuth},
		{402, `{"error":{"message":"Insufficient credits"}}`, ClassPayment},
		{500, `oops`, ClassUpstream5xx},
		{503, `{"error":"overloaded"}`, ClassUpstream5xx},
		{529, ``, ClassUpstream5xx},
		{504, ``, ClassTimeout},
		{400, `{"error":{"message":"This model's maximum context length is 8192 tokens"}}`, ClassContextLength},
		{400, `{"error":{"code":"context_length_exceeded","message":"too long"}}`, ClassContextLength},
		{400, `{"error":{"code":"content_filter","message":"blocked"}}`, ClassContentFilter},
		{400, `{"error":{"message":"bad temperature"}}`, ClassBadRequest},
		{404, `{"error":{"message":"model not found"}}`, ClassBadRequest},
	} {
		if got := FromResponse(c.status, nil, []byte(c.body)).Class; got != c.want {
			t.Errorf("%d %s: got %s want %s", c.status, c.body, got, c.want)
		}
	}
}

func TestFromErrorBodyUsesNumericCode(t *testing.T) {
	e := FromErrorBody([]byte(`{"error":{"code":429,"message":"limited"}}`))
	if e.Class != ClassRateLimited || e.Status != 429 || e.Message != "limited" {
		t.Fatalf("%+v", e)
	}
	if e := FromErrorBody([]byte(`{"error":{"message":"?"}}`)); e.Class != ClassUpstream5xx {
		t.Fatalf("no code should mean 502: %+v", e)
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if d := ParseRetryAfter("12", now); d != 12*time.Second {
		t.Errorf("seconds: %v", d)
	}
	if d := ParseRetryAfter(now.Add(30*time.Second).Format(http.TimeFormat), now); d != 30*time.Second {
		t.Errorf("date: %v", d)
	}
	if d := ParseRetryAfter("soon", now); d != 0 {
		t.Errorf("garbage: %v", d)
	}
}
