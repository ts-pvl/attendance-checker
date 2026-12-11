package broadcast

import (
	"errors"
	"strings"
	"time"

	"attendance/internal/bot"
)

// Outcome is what one send attempt came to.
type Outcome int

const (
	OutSent        Outcome = iota
	OutRateLimited         // Telegram asked us to wait (429); the attempt does not count
	OutRetry               // the message was not accepted; trying again is safe
	OutFailed              // will not get better by itself
	OutUnknown             // the message may or may not have been delivered
)

// Short reasons shown to staff (i18n keys "bc.reason.<reason>").
const (
	ReasonBlocked  = "blocked"        // the student blocked the bot or left Telegram
	ReasonChatGone = "chat_gone"      // Telegram has no such chat
	ReasonMarkup   = "markup"         // Telegram could not read the text
	ReasonDown     = "telegram_down"  // Telegram did not take it, even after retries
	ReasonUnknown  = "unknown_result" // the answer was lost: it may have been delivered
	ReasonRejected = "rejected"       // refused for another reason
)

const defaultRetryAfter = 5 * time.Second

// Result is the classified answer of one attempt.
type Result struct {
	Outcome    Outcome
	Reason     string
	Code       int           // Telegram's or HTTP's code, for the technical log
	RetryAfter time.Duration // for OutRateLimited
	Detail     string        // for the technical log only, at most 200 bytes
	Markup     bool          // Telegram cannot read the text: it will fail for everyone
}

// Classify decides what to do about the error of one send. Only failures
// that prove the message did not go are retried by themselves; everything
// uncertain is OutUnknown and is never retried without a person deciding.
func Classify(err error) Result {
	if err == nil {
		return Result{Outcome: OutSent}
	}
	res := Result{Detail: cut(err.Error(), 200)}
	var ae *bot.APIError
	if errors.As(err, &ae) {
		res.Code = ae.Code
		d := strings.ToLower(ae.Description)
		switch {
		case ae.Code == 429:
			res.Outcome = OutRateLimited
			res.RetryAfter = time.Duration(ae.RetryAfter) * time.Second
			if res.RetryAfter <= 0 {
				res.RetryAfter = defaultRetryAfter
			}
		case ae.Code >= 500:
			res.Outcome, res.Reason = OutRetry, ReasonDown
		case ae.Code == 403:
			res.Outcome, res.Reason = OutFailed, ReasonBlocked
		case ae.Code == 400 && containsAny(d, "parse entities", "find end of the entity", "start tag", "end tag", "message is too long", "message text is empty"):
			res.Outcome, res.Reason, res.Markup = OutFailed, ReasonMarkup, true
		case ae.Code == 400 && containsAny(d, "chat not found", "user not found", "peer_id_invalid", "chat_id is empty"):
			res.Outcome, res.Reason = OutFailed, ReasonChatGone
		default:
			res.Outcome, res.Reason = OutFailed, ReasonRejected
		}
		return res
	}
	var se *bot.SendError
	if errors.As(err, &se) && se.Safe {
		res.Outcome, res.Reason = OutRetry, ReasonDown
		return res
	}
	res.Outcome, res.Reason = OutUnknown, ReasonUnknown
	return res
}

func containsAny(s string, subs ...string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
