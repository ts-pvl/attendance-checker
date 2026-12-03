package bot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const secretToken = "123456:SECRET-TOKEN-VALUE"

func apiFor(srv *httptest.Server) *API { return NewAPIAt(srv.URL + "/bot" + secretToken) }

func TestSendHTMLRequest(t *testing.T) {
	var got map[string]any
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &got)
		io.WriteString(w, `{"ok":true,"result":{"message_id":7}}`)
	}))
	defer srv.Close()
	if err := apiFor(srv).SendHTML(context.Background(), 4242, "<b>hi</b>"); err != nil {
		t.Fatal(err)
	}
	if path != "/bot"+secretToken+"/sendMessage" {
		t.Errorf("path %s", path)
	}
	if got["chat_id"] != float64(4242) || got["text"] != "<b>hi</b>" || got["parse_mode"] != "HTML" {
		t.Errorf("body %v", got)
	}
	if lp, _ := got["link_preview_options"].(map[string]any); lp["is_disabled"] != true {
		t.Errorf("link preview is not disabled: %v", got)
	}
}

func TestSendHTMLErrors(t *testing.T) {
	reply := func(code int, body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			io.WriteString(w, body)
		}))
	}
	t.Run("429 carries retry_after", func(t *testing.T) {
		srv := reply(429, `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 7","parameters":{"retry_after":7}}`)
		defer srv.Close()
		var ae *APIError
		err := apiFor(srv).SendHTML(context.Background(), 1, "x")
		if !errors.As(err, &ae) || ae.Code != 429 || ae.RetryAfter != 7 {
			t.Errorf("%v", err)
		}
	})
	t.Run("403 blocked", func(t *testing.T) {
		srv := reply(403, `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`)
		defer srv.Close()
		var ae *APIError
		err := apiFor(srv).SendHTML(context.Background(), 1, "x")
		if !errors.As(err, &ae) || ae.Code != 403 || !strings.Contains(ae.Description, "blocked") {
			t.Errorf("%v", err)
		}
	})
	t.Run("error code missing: HTTP status is used", func(t *testing.T) {
		srv := reply(502, `{"ok":false,"description":"Bad Gateway"}`)
		defer srv.Close()
		var ae *APIError
		if err := apiFor(srv).SendHTML(context.Background(), 1, "x"); !errors.As(err, &ae) || ae.Code != 502 {
			t.Errorf("%v", err)
		}
	})
	t.Run("a reply that is not JSON: the message may have gone", func(t *testing.T) {
		srv := reply(502, `<html>Bad Gateway</html>`)
		defer srv.Close()
		var se *SendError
		err := apiFor(srv).SendHTML(context.Background(), 1, "x")
		if !errors.As(err, &se) || se.Safe {
			t.Errorf("%v", err)
		}
	})
	t.Run("connection refused: nothing was sent", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		api := apiFor(srv)
		srv.Close()
		var se *SendError
		err := api.SendHTML(context.Background(), 1, "x")
		if !errors.As(err, &se) || !se.Safe {
			t.Fatalf("%v", err)
		}
		if strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "/bot") {
			t.Errorf("the token or the request URL is in the error: %v", err)
		}
	})
	t.Run("connection closed after the request: the message may have gone", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.ReadAll(r.Body)
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		}))
		defer srv.Close()
		var se *SendError
		err := apiFor(srv).SendHTML(context.Background(), 1, "x")
		if !errors.As(err, &se) || se.Safe {
			t.Errorf("%v", err)
		}
	})
	t.Run("timeout while waiting: the message may have gone", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
		defer srv.Close()
		defer close(release)
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		var se *SendError
		err := apiFor(srv).SendHTML(ctx, 1, "x")
		if !errors.As(err, &se) || se.Safe {
			t.Errorf("%v", err)
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("token in error: %v", err)
		}
	})
	t.Run("unresolvable host: nothing was sent", func(t *testing.T) {
		api := NewAPIAt("http://nonexistent.invalid/bot" + secretToken)
		var se *SendError
		err := api.SendHTML(context.Background(), 1, "x")
		if !errors.As(err, &se) || !se.Safe {
			t.Fatalf("%v", err)
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("token in error: %v", err)
		}
	})
}

// A dial that fails is the only transport error that proves nothing was sent.
func TestNotSent(t *testing.T) {
	if !notSent(&net.OpError{Op: "dial", Err: errors.New("refused")}) {
		t.Error("dial failure should be safe")
	}
	if notSent(&net.OpError{Op: "read", Err: errors.New("reset")}) {
		t.Error("a read failure is not safe")
	}
	if notSent(context.DeadlineExceeded) {
		t.Error("a bare timeout is not safe")
	}
}
