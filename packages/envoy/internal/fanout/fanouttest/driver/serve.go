package driver

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// The commands that a driver takes over HTTP, each a POST with an Ask as its body, and State as its answer.
const (
	AskCome   = "come"
	AskLeave  = "leave"
	AskForget = "forget"
	AskPlay   = "play"
	AskSend   = "send"
	AskState  = "state"
	AskEnd    = "end"
)

// Ask is what a command needs beside its name: Over of a come, Began of a play, and Each of a send.
type Ask struct {
	Over  time.Duration `json:"over,omitempty"`
	Began time.Time     `json:"began,omitzero"`
	Each  int           `json:"each,omitempty"`
}

const wordHeader = "Pace-Word"

// Handler takes the commands of those who know the driver's word. AskEnd closes d, and ends is called once d is closed.
func (d *Driver) Handler(ends func()) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d.cfg.Word == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get(wordHeader)), []byte(d.cfg.Word)) != 1 {
			http.Error(w, "the request does not hold this driver's word", http.StatusForbidden)
			return
		}
		var ask Ask
		if err := json.NewDecoder(r.Body).Decode(&ask); err != nil {
			http.Error(w, fmt.Sprintf("read what is asked: %v", err), http.StatusBadRequest)
			return
		}
		var err error
		switch what := strings.TrimPrefix(r.URL.Path, "/"); what {
		case AskCome:
			err = d.Come(ask.Over)
		case AskLeave:
			err = d.Leave()
		case AskForget:
			err = d.Forget()
		case AskPlay:
			if ask.Began.IsZero() {
				err = errors.New("a play needs the time at which it began")
				break
			}
			err = d.Play(ask.Began)
		case AskSend:
			err = d.Send(r.Context(), ask.Each)
		case AskState:
		case AskEnd:
			defer ends()
			err = d.End()
		default:
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(d.State())
	})
}

// Tell gives the driver at the address at, which wants to hear word, the command what, and returns how it stands then.
func Tell(ctx context.Context, at, word, what string, ask Ask) (State, error) {
	failed := func(err error) (State, error) { return State{}, fmt.Errorf("tell %s to %s: %w", at, what, err) }
	body, err := json.Marshal(ask)
	if err != nil {
		return failed(err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+at+"/"+what, bytes.NewReader(body))
	if err != nil {
		return failed(err)
	}
	request.Header.Set(wordHeader, word)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return failed(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		text, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return failed(errors.New(strings.TrimSpace(string(text))))
	}
	var state State
	if err := json.NewDecoder(response.Body).Decode(&state); err != nil {
		return failed(err)
	}
	return state, nil
}
