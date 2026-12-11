package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

// sendTimeout bounds one broadcast message; the shared client's 75 s is for
// long polling and would hold the queue far too long.
const sendTimeout = 20 * time.Second

// NewAPIAt is NewAPI for another base address ("http://host/bot<token>"):
// tests and local fakes of Telegram.
func NewAPIAt(base string) *API {
	return &API{base: base, client: &http.Client{Timeout: 75 * time.Second}}
}

// SendError is a failure before Telegram answered. Safe means the request
// never reached Telegram (the connection could not be made), so sending again
// cannot duplicate the message. Otherwise the message may have been delivered.
type SendError struct {
	Safe bool
	Err  error
}

func (e *SendError) Error() string { return e.Err.Error() }
func (e *SendError) Unwrap() error { return e.Err }

// notSent reports whether err proves that the request was never sent: only a
// failed dial does (refused, no route, DNS failure, connect timeout).
func notSent(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// SendHTML sends text in Telegram's HTML parse mode, without a link preview.
// Errors are an *APIError (Telegram answered with an error) or a *SendError.
func (a *API) SendHTML(ctx context.Context, chatID int64, html string) error {
	body, err := json.Marshal(map[string]any{
		"chat_id":              chatID,
		"text":                 html,
		"parse_mode":           "HTML",
		"link_preview_options": map[string]bool{"is_disabled": true},
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base+"/sendMessage", bytes.NewReader(body))
	if err != nil {
		return &SendError{Safe: true, Err: errors.New("telegram sendMessage: bad request")}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		// The URL contains the bot token: keep only the cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return &SendError{Safe: notSent(err), Err: fmt.Errorf("telegram sendMessage: %w", err)}
	}
	defer resp.Body.Close()
	var r response
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&r); err != nil {
		return &SendError{Err: fmt.Errorf("telegram sendMessage: bad response (HTTP %d)", resp.StatusCode)}
	}
	if !r.OK {
		code := r.ErrorCode
		if code == 0 {
			code = resp.StatusCode
		}
		return &APIError{Code: code, Description: r.Description, RetryAfter: r.Parameters.RetryAfter}
	}
	return nil
}
