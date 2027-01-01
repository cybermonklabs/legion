package envoy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The listener answers a stopped-move read of a session that still has a registry entry 409 with
// the code still_registered (listenerwire.CodeStillRegistered), and the client reads it from both
// stopped views as ErrStillRegistered, which is not ErrUnavailable, so a caller tells "the
// listener still holds the source's entry" from "the listener did not answer". The controls: a 409
// with no code is ErrUnavailable, and the 404 an earlier listener gave is ErrNotFound; neither is
// ErrStillRegistered.
func TestAStoppedMoveReadOfARegisteredSessionIsErrStillRegistered(t *testing.T) {
	const reason = "the session still has a registration"
	views := []struct {
		name string
		read func(*Client) error
	}{
		{"stopped-move-registration", func(c *Client) error {
			_, err := c.StoppedMoveRegistration(context.Background(), "s1")
			return err
		}},
		{"stopped-move-owner", func(c *Client) error {
			_, err := c.StoppedMoveOwner(context.Background(), "s1")
			return err
		}},
	}
	for _, row := range []struct {
		name                              string
		status                            int
		body                              string
		registered, unavailable, notFound bool
	}{
		{"changed: the 409 with code still_registered", http.StatusConflict, `{"code":"still_registered","error":"` + reason + `"}`, true, false, false},
		{"preserved: a 409 with no code", http.StatusConflict, `{"error":"` + reason + `"}`, false, true, false},
		{"preserved: the 404 of an earlier listener", http.StatusNotFound, `{"error":"` + reason + `"}`, false, false, true},
	} {
		for _, view := range views {
			t.Run(row.name+" from "+view.name, func(t *testing.T) {
				listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/v1/registry/s1" || r.URL.Query().Get("view") != view.name {
						http.NotFound(w, r)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(row.status)
					_, _ = w.Write([]byte(row.body))
				}))
				defer listener.Close()
				err := view.read(New(listener.URL))
				if err == nil {
					t.Fatalf("the read answered %d %s succeeded", row.status, row.body)
				}
				if got := errors.Is(err, ErrStillRegistered); got != row.registered {
					t.Errorf("the read answered %d %s gave %v, ErrStillRegistered %v; want %v", row.status, row.body, err, got, row.registered)
				}
				if got := errors.Is(err, ErrUnavailable); got != row.unavailable {
					t.Errorf("the read answered %d %s gave %v, ErrUnavailable %v; want %v", row.status, row.body, err, got, row.unavailable)
				}
				if got := errors.Is(err, ErrNotFound); got != row.notFound {
					t.Errorf("the read answered %d %s gave %v, ErrNotFound %v; want %v", row.status, row.body, err, got, row.notFound)
				}
			})
		}
	}
}
