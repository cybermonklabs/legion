package live

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/serverwait"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
)

const (
	signInWait    = 30 * time.Second
	longestAnswer = 1 << 20

	connectionsKept = 64
)

// NewSignIn is the sign-in service at base, which takes the token that reader gives. Each request
// reads the token anew, since a move lasts longer than one.
func NewSignIn(base string, reader natscred.TokenReader) (sessionmove.SignIn, error) {
	return newSignIn(base, reader)
}

// NewOperator is the sign-in service at base for the operator, whose token reader gives.
func NewOperator(base string, reader natscred.TokenReader) (sessionmove.Operator, error) {
	return newSignIn(base, reader)
}

func newSignIn(base string, reader natscred.TokenReader) (*signIn, error) {
	parsed, err := url.Parse(base)
	if err != nil || !cipherclient.TrustedBrokerURL(base) || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("the sign-in service's URL must be https, or http on a loopback host, with no credential and no query")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = connectionsKept
	return &signIn{base: strings.TrimRight(base, "/"), token: reader, client: &http.Client{
		Transport:     transport,
		Timeout:       signInWait,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

type signIn struct {
	base   string
	token  natscred.TokenReader
	client *http.Client
}

type changeAnswer struct {
	Place    uint64    `json:"place"`
	Link     string    `json:"link"`
	At       time.Time `json:"at"`
	Transfer string    `json:"transfer"`
	To       string    `json:"to"`
}

type recordedChange struct {
	changeAnswer
	Ended *bool `json:"from_path_ended"`
}

func (c recordedChange) read() (sessionmove.Change, error) {
	if c.Place == 0 || !native.ValidLink(c.Link) || !native.ValidTransferID(c.Transfer) || c.At.IsZero() || !isSide(c.To) && c.To != sessionmove.PathUnknown || c.Ended == nil {
		return sessionmove.Change{}, errors.New("its answer names a change that is none")
	}
	return sessionmove.Change{TransferID: c.Transfer, Place: c.Place, Link: c.Link, At: c.At, Side: native.Side(c.To), Ended: *c.Ended}, nil
}

func isSide(word string) bool {
	return word == string(native.SideLegacy) || word == string(native.SideNative)
}

func isPath(word string) bool {
	return isSide(word) || word == sessionmove.PathNone || word == sessionmove.PathUnknown
}

func (s *signIn) Read(ctx context.Context, sessionID string) (sessionmove.Path, error) {
	var answer struct {
		Path     string           `json:"path"`
		Link     string           `json:"link"`
		Programs *[]native.Side   `json:"program_paths"`
		Offered  *bool            `json:"offered"`
		Changes  []recordedChange `json:"changes"`
	}
	if err := s.ask(ctx, http.MethodGet, pathOf(sessionID), nil, &answer); err != nil {
		return sessionmove.Path{}, err
	}
	if !isPath(answer.Path) || answer.Link != "" && !native.ValidLink(answer.Link) || answer.Offered == nil || answer.Changes == nil {
		return sessionmove.Path{}, &sessionmove.Unanswered{Err: errors.New("its answer is not a session's path")}
	}
	path := sessionmove.Path{Path: answer.Path, Link: answer.Link, Offered: *answer.Offered}
	if answer.Programs != nil {
		path.Programs = *answer.Programs
	}
	for _, recorded := range answer.Changes {
		change, err := recorded.read()
		if newest := len(path.Changes); err == nil && newest > 0 && change.Place <= path.Changes[newest-1].Place {
			err = errors.New("its answer names the changes in no order")
		}
		if err != nil {
			return sessionmove.Path{}, &sessionmove.Unanswered{Err: err}
		}
		path.Changes = append(path.Changes, change)
	}
	return path, nil
}

func (s *signIn) Change(ctx context.Context, sessionID string, request sessionmove.Request) (sessionmove.Answer, error) {
	from := native.SideLegacy
	if request.To == native.SideLegacy {
		from = native.SideNative
	}
	var answer struct {
		Path   string        `json:"path"`
		Change *changeAnswer `json:"change"`
		Ended  *bool         `json:"from_path_ended"`
	}
	if err := s.ask(ctx, http.MethodPut, pathOf(sessionID), map[string]string{
		"transfer": request.TransferID, "from": string(from), "to": string(request.To), "after": request.After,
	}, &answer); err != nil {
		return sessionmove.Answer{}, err
	}
	if !isPath(answer.Path) || answer.Change == nil {
		return sessionmove.Answer{}, &sessionmove.Unanswered{Err: errors.New("its answer names no path or no change")}
	}
	change, err := recordedChange{*answer.Change, answer.Ended}.read()
	if err != nil {
		return sessionmove.Answer{}, &sessionmove.Unanswered{Err: err}
	}
	return sessionmove.Answer{Path: answer.Path, Change: change}, nil
}

func (s *signIn) NewLink(ctx context.Context, sessionID string, path native.Side, after string) (string, error) {
	var answer struct {
		Path string `json:"path"`
		Link string `json:"link"`
	}
	if err := s.ask(ctx, http.MethodPut, pathOf(sessionID), map[string]string{"from": "any", "to": string(path), "after": after}, &answer); err != nil {
		return "", err
	}
	if answer.Path != string(path) || !native.ValidLink(answer.Link) || answer.Link == after {
		return "", &sessionmove.Unanswered{Err: errors.New("its answer names no new link")}
	}
	return answer.Link, nil
}

func (s *signIn) Restore(ctx context.Context, sessionID string, request sessionmove.Restore) error {
	body := struct {
		From     string      `json:"from"`
		To       native.Side `json:"to"`
		Transfer string      `json:"transfer,omitempty"`
		Place    uint64      `json:"place,omitempty"`
	}{"any", request.To, request.TransferID, request.Place}
	return s.ask(ctx, http.MethodPut, pathOf(sessionID), body, &struct{}{})
}

func (s *signIn) Changed(ctx context.Context, after string) (page []sessionmove.ChangedPath, next string, err error) {
	query := url.Values{"changed_since": {time.Unix(0, 0).UTC().Format(time.RFC3339)}}
	if after != "" {
		query.Set("after", after)
	}
	var answer struct {
		Changes []struct {
			Session string        `json:"session"`
			Path    string        `json:"path"`
			Change  *changeAnswer `json:"change"`
			Ended   *bool         `json:"from_path_ended"`
		} `json:"changes"`
		Next string `json:"next"`
	}
	if err := s.ask(ctx, http.MethodGet, "/v1/nats/sessions?"+query.Encode(), nil, &answer); err != nil {
		return nil, "", err
	}
	if answer.Changes == nil || after != "" && answer.Next == after {
		return nil, "", &sessionmove.Unanswered{Err: errors.New("its answer is no page of changed paths")}
	}
	for _, row := range answer.Changes {
		if !isPath(row.Path) || row.Change == nil || row.Session == "" {
			return nil, "", &sessionmove.Unanswered{Err: errors.New("its answer names a session without its change")}
		}
		change, err := recordedChange{*row.Change, row.Ended}.read()
		if err != nil {
			return nil, "", &sessionmove.Unanswered{Err: err}
		}
		page = append(page, sessionmove.ChangedPath{Session: row.Session, Path: sessionmove.Path{Path: row.Path, Changes: []sessionmove.Change{change}}})
	}
	return page, answer.Next, nil
}

func pathOf(sessionID string) string {
	return "/v1/nats/sessions/" + url.PathEscape(sessionID) + "/path"
}

func (s *signIn) ask(ctx context.Context, method, path string, body, answer any) error {
	unanswered := func(err error) error { return &sessionmove.Unanswered{Err: err} }
	token, err := s.token.Read()
	if err != nil {
		return unanswered(err)
	}
	var sent io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return unanswered(err)
		}
		sent = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(ctx, method, s.base+path, sent)
	if err != nil {
		return unanswered(errors.New("the request could not be made"))
	}
	request.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := s.client.Do(request)
	if err != nil {
		var asked *url.Error
		if errors.As(err, &asked) {
			err = asked.Err
		}
		return unanswered(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, longestAnswer+1))
	switch {
	case err != nil:
		return unanswered(fmt.Errorf("read its answer: %w", err))
	case response.StatusCode == http.StatusOK && len(raw) > longestAnswer:
		return unanswered(errors.New("its answer is too long"))
	case response.StatusCode != http.StatusOK:
		return refusal(response, raw)
	case json.Unmarshal(raw, answer) != nil:
		return unanswered(errors.New("its answer cannot be read"))
	}
	return nil
}

var refusalCode = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)

func refusal(response *http.Response, raw []byte) error {
	var said struct {
		Error any    `json:"error"`
		Code  any    `json:"code"`
		Path  string `json:"path"`
	}
	_ = json.Unmarshal(raw, &said)
	code := "http_" + strconv.Itoa(response.StatusCode)
	for _, word := range []any{said.Code, said.Error} {
		if text, is := word.(string); is && refusalCode.MatchString(text) && !native.ValidLink(text) {
			code = text
		}
	}
	if response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= http.StatusInternalServerError {
		again, _ := serverwait.Read(response.Header, time.Now())
		return &sessionmove.Unanswered{
			Code:   code,
			Closed: response.StatusCode == http.StatusServiceUnavailable,
			Again:  again,
			Err:    fmt.Errorf("it answered %s", code),
		}
	}
	if !isPath(said.Path) {
		said.Path = ""
	}
	return &sessionmove.Refused{Code: code, Path: said.Path}
}
