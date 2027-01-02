// Package sessionmovetest stands in for the sign-in service, which holds each session's path.
package sessionmovetest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// SignIn judges the requests for one session as the service does. State and Judge take one call at a
// time, and the answers over HTTP hold the lock themselves.
type SignIn struct {
	sync.Mutex

	Path     string
	Link     string
	Programs []native.Side
	Offered  bool
	OldEnded bool
	Changes  []sessionmove.Change
	Requests int
	Fences   int
	Answers  func(request *sessionmove.Request) error

	FenceAnswer error

	Now       func() time.Time
	OldLogins time.Duration

	Session, Token, Words string
	OperatorToken         string

	used  map[string]string
	links int
}

// NewSignIn is the service with a session on the old path that may go to the new one.
func NewSignIn(now func() time.Time, oldLogins time.Duration) *SignIn {
	s := &SignIn{
		Path: string(native.SideLegacy), Programs: []native.Side{native.SideLegacy, native.SideNative}, Offered: true,
		Now: now, OldLogins: oldLogins, used: map[string]string{},
	}
	s.Link = s.NewLink()
	return s
}

// NewLink is a link that no path has had.
func (s *SignIn) NewLink() string {
	s.links++
	return fmt.Sprintf("%064x", s.links)
}

// Links answers how many links it has given.
func (s *SignIn) Links() int { return s.links }

// Move changes the session's path as a request with the id transfer does.
func (s *SignIn) Move(transfer string, to native.Side) {
	s.Link, s.Path = s.NewLink(), string(to)
	s.Changes = append(s.Changes, sessionmove.Change{TransferID: transfer, Place: uint64(len(s.Changes) + 1), Link: s.Link, At: s.Now(), Side: to})
}

func (s *SignIn) judged(c sessionmove.Change) sessionmove.Change {
	c.Ended = s.Now().Sub(c.At) >= s.OldLogins
	return c
}

// State answers a read of the session's path.
func (s *SignIn) State() (sessionmove.Path, error) {
	if s.Answers != nil {
		if err := s.Answers(nil); err != nil {
			return sessionmove.Path{}, err
		}
	}
	path := sessionmove.Path{Path: s.Path, Link: s.Link, Programs: s.Programs, Offered: s.Offered}
	for _, c := range s.Changes {
		path.Changes = append(path.Changes, s.judged(c))
	}
	return path, nil
}

// Judge answers a request for a path.
func (s *SignIn) Judge(request sessionmove.Request) (sessionmove.Answer, error) {
	s.Requests++
	if s.Answers != nil {
		if err := s.Answers(&request); err != nil {
			return sessionmove.Answer{}, err
		}
	}
	moved := false
	for _, c := range s.Changes {
		moved = moved || c.TransferID == request.TransferID
		if c.TransferID == request.TransferID && c.Side == request.To {
			return sessionmove.Answer{Path: s.Path, Change: s.judged(c)}, nil
		}
	}
	refuse := func(code string, usesUp bool) (sessionmove.Answer, error) {
		if usesUp {
			s.used[request.TransferID] = code
		}
		return sessionmove.Answer{}, &sessionmove.Refused{Code: code, Path: s.Path}
	}
	if code := s.used[request.TransferID]; code != "" {
		return refuse(code, false)
	}
	switch newest := len(s.Changes) - 1; {
	case s.Path == sessionmove.PathUnknown:
		return sessionmove.Answer{}, &sessionmove.Unanswered{Closed: true, Err: errors.New("the path is unknown")}
	case s.Path == sessionmove.PathNone:
		return refuse("no_path", true)
	case s.Path == string(request.To) || s.Link != request.After:
		return refuse("other_path", true)
	case newest >= 0 && s.Changes[newest].TransferID != request.TransferID && !s.judged(s.Changes[newest]).Ended:
		return refuse("change_open", false)
	case s.OldEnded && request.To == native.SideLegacy:
		return refuse("old_path_ended", false)
	case !slices.Contains(s.Programs, request.To):
		return refuse("program_too_old", !moved)
	case request.To == native.SideNative && !s.Offered:
		return refuse("not_offered", !moved)
	}
	s.Move(request.TransferID, request.To)
	return sessionmove.Answer{Path: s.Path, Change: s.judged(s.Changes[len(s.Changes)-1])}, nil
}

// Fence answers the operator's request for a new link of the path that stands.
func (s *SignIn) Fence(path native.Side, after string) (string, error) {
	s.Fences++
	switch {
	case s.FenceAnswer != nil:
		return "", s.FenceAnswer
	case s.Path == sessionmove.PathNone:
		return "", &sessionmove.Refused{Code: "no_path", Path: s.Path}
	case s.Path != string(path) || s.Link != after:
		return "", &sessionmove.Refused{Code: "other_path", Path: s.Path}
	}
	s.Link = s.NewLink()
	return s.Link, nil
}

// Restore answers a request for a path in the mode after a restore of the service's database.
func (s *SignIn) Restore(request sessionmove.Restore) error {
	s.Requests++
	newest := uint64(0)
	if len(s.Changes) > 0 {
		newest = s.Changes[len(s.Changes)-1].Place
	}
	switch {
	case s.used[request.TransferID] != "":
		return &sessionmove.Refused{Code: "transfer_used", Path: s.Path}
	case request.TransferID != "" && request.Place <= newest:
		return nil
	}
	s.Link, s.Path = s.NewLink(), string(request.To)
	if request.TransferID != "" {
		s.Changes = append(s.Changes, sessionmove.Change{TransferID: request.TransferID, Place: request.Place, Link: s.Link, At: s.Now(), Side: request.To})
	}
	return nil
}

// UseUp takes the id transfer for another session's change.
func (s *SignIn) UseUp(transfer string) { s.used[transfer] = "another session" }

type wireChange struct {
	Place    uint64    `json:"place"`
	Link     string    `json:"link"`
	At       time.Time `json:"at"`
	Transfer string    `json:"transfer"`
	To       string    `json:"to"`
	Ended    *bool     `json:"from_path_ended,omitempty"`
}

func wire(c sessionmove.Change) wireChange {
	return wireChange{Place: c.Place, Link: c.Link, At: c.At, Transfer: c.TransferID, To: string(c.Side)}
}

// ServeHTTP answers for Session to a caller with Token, in the service's own form, and gives a new link only to a
// caller with OperatorToken. Words are in the message of each refusal, which no output of the command may repeat.
func (s *SignIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.Lock()
	defer s.Unlock()
	isOperator := s.OperatorToken != "" && r.Header.Get("Authorization") == "Bearer "+s.OperatorToken
	if r.URL.Path != "/v1/nats/sessions/"+s.Session+"/path" || !isOperator && r.Header.Get("Authorization") != "Bearer "+s.Token {
		http.Error(w, s.Words, http.StatusTeapot)
		return
	}
	if r.Method == http.MethodGet {
		path, err := s.State()
		if err != nil {
			s.refuse(w, err)
			return
		}
		changes := []wireChange{}
		for _, c := range path.Changes {
			change := wire(c)
			change.Ended = &c.Ended
			changes = append(changes, change)
		}
		answer(w, http.StatusOK, map[string]any{"path": path.Path, "link": path.Link, "program_paths": path.Programs, "offered": path.Offered, "changes": changes})
		return
	}
	var body struct{ Transfer, From, To, After string }
	err := json.NewDecoder(r.Body).Decode(&body)
	if err == nil && body.From == "any" && body.Transfer == "" && native.ValidLink(body.After) {
		if !isOperator {
			s.refuse(w, &sessionmove.Refused{Code: "not_operator"})
			return
		}
		link, err := s.Fence(native.Side(body.To), body.After)
		if err != nil {
			s.refuse(w, err)
			return
		}
		answer(w, http.StatusOK, map[string]any{"path": s.Path, "link": link})
		return
	}
	request := sessionmove.Request{TransferID: body.Transfer, To: native.Side(body.To), After: body.After}
	if from := map[string]string{"native": "legacy", "legacy": "native"}[body.To]; err != nil || from == "" || from != body.From || !native.ValidTransferID(body.Transfer) || !native.ValidLink(body.After) {
		s.refuse(w, &sessionmove.Refused{Code: "invalid"})
		return
	}
	made, err := s.Judge(request)
	if err != nil {
		s.refuse(w, err)
		return
	}
	answer(w, http.StatusOK, map[string]any{"path": made.Path, "change": wire(made.Change), "from_path_ended": made.Change.Ended})
}

func (s *SignIn) refuse(w http.ResponseWriter, err error) {
	var refused *sessionmove.Refused
	if !errors.As(err, &refused) {
		again := time.Second
		var unanswered *sessionmove.Unanswered
		if errors.As(err, &unanswered) {
			again = max(again, unanswered.Again)
		}
		w.Header().Set("Retry-After", strconv.Itoa(int(again/time.Second)))
		answer(w, http.StatusServiceUnavailable, map[string]string{"error": "try_again", "message": s.Words})
		return
	}
	status, known := map[string]int{"invalid": http.StatusBadRequest, "not_operator": http.StatusForbidden, "service_ended": http.StatusForbidden, "no_path": http.StatusNotFound}[refused.Code]
	if !known {
		status = http.StatusConflict
	}
	answer(w, status, map[string]string{"error": refused.Code, "message": s.Words, "path": refused.Path})
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
