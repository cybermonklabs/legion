package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// ErrNoEnd is wrapped by the refusal of a login whose end is not known.
var ErrNoEnd = errors.New("the login has no known end")

const (
	useWrite  = "write"
	useRead   = "read"
	useAnswer = "answer"
)

const (
	pingEvery  = 5 * time.Second
	writeLimit = 5 * time.Second
	leastLife  = 0.7
	renewShare = 10
)

// answerRoom is above the largest pull of fan-out, 500 rows (internal/fanout/state).
const answerRoom = 2048

type servers struct {
	name string
	urls []string
}

type connection struct {
	*nats.Conn
	token string
}

func userOf(use string) string {
	if use == useAnswer {
		return natscred.FanoutAnswerUser
	}
	return natscred.FanoutUser
}

func (s *Service) connect(life *Life, at *servers, use string) (*connection, error) {
	token, err := s.token.Read()
	if err != nil {
		return nil, err
	}
	user := userOf(use)
	signIn := func(o *nats.Options) error {
		if err := nats.UserInfo(user, token)(o); err != nil {
			return err
		}
		return nats.NoReconnect()(o)
	}
	round, end := context.WithCancelCause(life.ctx)
	defer end(nil)
	options := []bus.DialOption{
		bus.WithCredential(signIn, &oneRound{left: len(at.urls), end: end}), bus.WithRemoteNATSAuthorization(true), bus.WithLogger(s.logger),
		bus.WithSilentCutDetection(), bus.WithSilentCutPingInterval(pingEvery), bus.WithWriteDeadline(writeLimit),
		bus.WithAnswerRoom(answerRoom),
	}
	if use != useAnswer {
		options = append(options, bus.WithInboxPrefix(natsgrant.FanoutInbox))
	}
	noEnvironment := func(string) (string, bool) { return "", false }
	conn, err := bus.DialContext(round, "envoy-fanout-"+at.name+"-"+use, at.urls, noEnvironment, options...)
	if err != nil {
		return nil, fmt.Errorf("sign %s in to the servers of the %s: %w", user, at.name, natsconn.ConnectionError(cmp.Or(context.Cause(round), err)))
	}
	s.running.Go(func() { s.watch(life, at, use, conn) })
	return &connection{Conn: conn, token: token}, nil
}

type oneRound struct {
	left int
	end  context.CancelCauseFunc
}

func (r *oneRound) Keep(context.Context, *nats.Conn) {}

func (r *oneRound) Failed(err error) {
	if r.left--; r.left == 0 {
		r.end(err)
	}
}

func (s *Service) watch(life *Life, at *servers, use string, conn *nats.Conn) {
	closed := conn.StatusChanged(nats.CLOSED)
	if !conn.IsClosed() {
		select {
		case <-life.ctx.Done():
			conn.Close()
			return
		case <-closed:
		}
	}
	ended := life.ctx.Err() != nil
	life.lose()
	silent := errors.Is(conn.LastError(), nats.ErrStaleConnection)
	if silent {
		s.series.silent.Inc(at.name, use)
	}
	if !ended {
		s.logger.Warn("fan-out lost a connection", "servers", at.name, "connection", use, "silent", silent, "error", natsconn.ConnectionError(conn.LastError()))
	}
}

func (s *Service) loginEnd(ctx context.Context, conn *connection, share float64) (span, error) {
	ctx, cancel := s.clock.WithTimeout(ctx, answerWait)
	defer cancel()
	began := s.clock.Now()
	reply, err := conn.RequestWithContext(ctx, natsgrant.LoginSubject, nil)
	if err != nil {
		return span{}, fmt.Errorf("%w: %s: %w", ErrNoEnd, natsgrant.LoginSubject, err)
	}
	var answer struct {
		Data struct {
			Expires time.Duration `json:"expires"`
		} `json:"data"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		return span{}, fmt.Errorf("%w: %s: %w", ErrNoEnd, natsgrant.LoginSubject, err)
	}
	if answer.Data.Expires <= 0 {
		return span{}, fmt.Errorf("%w: the server names none", ErrNoEnd)
	}
	return spanOf(began, min(answer.Data.Expires, natsgrant.MailLoginLife), conn.token, share)
}

type span struct{ until, renew time.Time }

func spanOf(began time.Time, longest time.Duration, token string, share float64) (span, error) {
	end, err := natscred.ExpiryOf(token)
	if err != nil {
		return span{}, fmt.Errorf("%w: %w", ErrNoEnd, err)
	}
	longest = min(longest, end.Sub(began))
	if longest <= 0 {
		return span{}, fmt.Errorf("%w: the token ended at %s", ErrNoEnd, end.UTC().Format(time.RFC3339))
	}
	life := time.Duration(float64(longest) * share)
	return span{until: began.Add(life), renew: began.Add(life - life/renewShare)}, nil
}
