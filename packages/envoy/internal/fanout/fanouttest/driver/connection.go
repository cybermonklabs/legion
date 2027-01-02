package driver

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natsurl"
)

func (s *session) dial(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
	failed, lost := events.Failed, events.Lost
	events.Failed = func(err error) {
		s.hears(time.Now(), "refused by NATS", err.Error())
		failed(err)
	}
	events.Lost = func(err error) {
		s.hears(time.Now(), "connection lost", err.Error())
		lost(err)
	}
	servers := natsurl.Named(s.d.cfg.Servers)
	server := servers[s.dials.Add(1)%uint64(len(servers))]
	rights.NATS = append(slices.Clone(rights.NATS), nats.IgnoreDiscoveredServers())
	if slices.ContainsFunc(servers, natsurl.AsksForTLS) {
		rights.NATS = append(rights.NATS, nats.Secure())
	}
	conn, err := nativeclient.NATS(nativeclient.NATSConfig{Servers: []string{server}, Session: s.name, Name: "driver"})(ctx, rights, events)
	if err != nil {
		s.hears(time.Now(), "no connection", err.Error())
		if s.login != nil {
			s.login.keeper.Failed(err)
		}
		return nil, err
	}
	s.d.record.signIns.line(s.name, time.Now(), rights.Context)
	return connection{conn, s}, nil
}

type connection struct {
	nativeclient.Connection
	s *session
}

// Send hands the request on, and lets the session read the answer to a list, a page or a receipt before the library does.
func (c connection) Send(subject string, header nats.Header, body []byte, id string) (nativeclient.Pending, error) {
	verb, _, _ := strings.Cut(strings.TrimPrefix(subject, native.CatchupPrefix), ".")
	if verb == native.SessionCallVerbList {
		c.s.asksForList(body, time.Now())
	}
	pending, err := c.Connection.Send(subject, header, body, id)
	if err != nil {
		return nil, err
	}
	switch verb {
	case native.SessionCallVerbMail:
		return answered{pending, func(raw []byte) {
			if a, err := native.DecodeSessionMailAnswer(raw); err == nil && a.Result != nil {
				c.s.paged(*a.Result, time.Now())
			}
		}}, nil
	case native.SessionCallVerbList:
		return answered{pending, func(raw []byte) {
			if a, err := native.DecodeSessionListAnswer(raw); err == nil && a.Result != nil {
				c.s.listed(*a.Result)
			}
		}}, nil
	case native.SessionCallVerbReceipt:
		again := c.s.givenAgain(body)
		return answered{pending, func(raw []byte) {
			if a, err := native.DecodeSessionReceiptAnswer(raw); err == nil && a.Result != nil {
				c.s.receipted(*a.Result, again, time.Now())
			}
		}}, nil
	}
	return pending, nil
}

func (s *session) givenAgain(body []byte) []native.SessionGivenID {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.back == nil && !slices.ContainsFunc(s.open, func(m message) bool { return m.givenAt != 0 }) {
		return nil
	}
	request, err := native.DecodeSessionReceiptRequest(body)
	if err != nil {
		return nil
	}
	return request.GivenAgain
}

type answered struct {
	nativeclient.Pending
	reads func(raw []byte)
}

func (a answered) Answer(ctx context.Context) ([]byte, error) {
	raw, err := a.Pending.Answer(ctx)
	if err == nil {
		a.reads(raw)
	}
	return raw, err
}
