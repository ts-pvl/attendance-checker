package broadcast

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"attendance/internal/bot"
)

func TestClassify(t *testing.T) {
	api := func(code int, desc string, retry int) error {
		return &bot.APIError{Code: code, Description: desc, RetryAfter: retry}
	}
	cases := []struct {
		name   string
		err    error
		out    Outcome
		reason string
		retry  time.Duration
	}{
		{"sent", nil, OutSent, "", 0},
		{"429 with retry_after", api(429, "Too Many Requests: retry after 7", 7), OutRateLimited, "", 7 * time.Second},
		{"429 without retry_after waits a default", api(429, "Too Many Requests", 0), OutRateLimited, "", 5 * time.Second},
		{"403 blocked", api(403, "Forbidden: bot was blocked by the user", 0), OutFailed, ReasonBlocked, 0},
		{"403 deactivated", api(403, "Forbidden: user is deactivated", 0), OutFailed, ReasonBlocked, 0},
		{"400 chat not found", api(400, "Bad Request: chat not found", 0), OutFailed, ReasonChatGone, 0},
		{"400 parse entities", api(400, "Bad Request: can't parse entities: Unsupported start tag \"x\" at byte offset 3", 0), OutFailed, ReasonMarkup, 0},
		{"400 too long", api(400, "Bad Request: message is too long", 0), OutFailed, ReasonMarkup, 0},
		{"400 anything else", api(400, "Bad Request: something new", 0), OutFailed, ReasonRejected, 0},
		{"401 bad token", api(401, "Unauthorized", 0), OutFailed, ReasonRejected, 0},
		{"500", api(500, "Internal Server Error", 0), OutRetry, ReasonDown, 0},
		{"502", api(502, "Bad Gateway", 0), OutRetry, ReasonDown, 0},
		{"connection never made", &bot.SendError{Safe: true, Err: errors.New("dial tcp: refused")}, OutRetry, ReasonDown, 0},
		{"connection broke after sending", &bot.SendError{Safe: false, Err: errors.New("EOF")}, OutUnknown, ReasonUnknown, 0},
		{"shut down while sending", context.Canceled, OutUnknown, ReasonUnknown, 0},
		{"anything unexpected is unknown, never retried", fmt.Errorf("strange"), OutUnknown, ReasonUnknown, 0},
		{"wrapped errors are seen through", fmt.Errorf("wrap: %w", api(403, "Forbidden: bot was blocked by the user", 0)), OutFailed, ReasonBlocked, 0},
	}
	for _, c := range cases {
		got := Classify(c.err)
		if got.Outcome != c.out || got.Reason != c.reason || got.RetryAfter != c.retry {
			t.Errorf("%s: %+v, want outcome %d reason %q retry %v", c.name, got, c.out, c.reason, c.retry)
		}
	}
	if r := Classify(api(403, "Forbidden: bot was blocked by the user", 0)); r.Code != 403 || r.Detail == "" {
		t.Errorf("code and detail are kept for the technical log: %+v", r)
	}
	if !Classify(api(400, "Bad Request: can't parse entities", 0)).Markup {
		t.Error("a markup error must halt the broadcast")
	}
	long := make([]byte, 500)
	for i := range long {
		long[i] = 'x'
	}
	if d := Classify(api(400, string(long), 0)).Detail; len(d) > 200 {
		t.Errorf("detail not cut: %d", len(d))
	}
}
