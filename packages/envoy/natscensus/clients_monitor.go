package natscensus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/redirects"
)

const (
	clientsAnswerBound = 256 << 20
	clientsLimit       = 1 << 30
	clientKind         = "Client"
)

var refusedLogins = []string{"Authentication Failure", "Authentication Timeout"}

var errNoList = errors.New("no list of its connections that ends within 256 MiB")

// ServerClients are the connections of one server, read from its monitoring port. Err says why there are
// none: then nothing else is set but Name.
//
// Now is the server's clock as it listed them. Its list of ended connections is whole since EndedSince: a
// server keeps the last ones alone, and none of before its start. Stores are the accounts that hold a
// stream there.
type ServerClients struct {
	Name, ID        string
	Now, EndedSince time.Time
	Clients         []ServerClient
	Stores          []string
	Err             error

	ended    uint64
	earliest time.Time
}

// ServerClient is a connection of a client or a leaf node, without those whose login the server refused.
// Name is what it gave itself. User is what the server admitted it as, and until its login has ended it can
// be what the client said. Account is $G where the server names none, also until the login has ended.
// Ended is zero for an open one.
type ServerClient struct {
	ID                  uint64
	Name, User, Account string
	Started, Ended      time.Time
}

// ReadMonitoredClients asks the monitoring port of each server for its connections, all servers at the same
// time, and gives them in the order of servers. Each request waits wait, bus.RequestTimeout where it is 0.
// A server that does not answer, or that starts anew meanwhile, has Err. The end of ctx ends the reading.
func ReadMonitoredClients(ctx context.Context, servers []MonitoredServer, wait time.Duration) ([]ServerClients, error) {
	if wait <= 0 {
		wait = bus.RequestTimeout
	}
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := redirects.Refused(&http.Client{Transport: transport})
	read := make([]ServerClients, len(servers))
	var asks sync.WaitGroup
	for i, server := range servers {
		asks.Go(func() {
			clients, err := monitor{server, client, wait}.clients(ctx)
			if err != nil {
				clients = ServerClients{Err: err}
			}
			clients.Name = server.Name
			read[i] = clients
		})
	}
	asks.Wait()
	return read, ctx.Err()
}

func (m monitor) clients(ctx context.Context) (read ServerClients, err error) {
	before, err := m.varz(ctx)
	if err != nil {
		return read, err
	}
	if err = m.ready(ctx); err != nil {
		return read, err
	}
	if read, err = m.connections(ctx); err != nil {
		return read, err
	}
	if read.ID != before.ID {
		return read, fmt.Errorf("%w: %q started anew while its connections were read", ErrPartial, m.Name)
	}
	read.EndedSince = before.Started
	if before.Open+read.ended < before.Total {
		read.EndedSince = cmp.Or(read.earliest, read.Now)
	}
	if read.Stores, err = m.stores(ctx); err != nil {
		return read, err
	}
	after, err := m.varz(ctx)
	if err == nil && after.ID != before.ID {
		err = fmt.Errorf("%w: %q started anew while its connections were read", ErrPartial, m.Name)
	}
	return read, err
}

func (s *ServerClients) add(l listed) {
	c := ServerClient{ID: l.ID, Name: l.Name, User: l.User, Account: cmp.Or(l.Account, globalAccount), Started: l.Started}
	if l.Ended != nil {
		c.Ended = *l.Ended
		if l.Kind == clientKind {
			s.ended++
		}
		if s.earliest.IsZero() || c.Ended.Before(s.earliest) {
			s.earliest = c.Ended
		}
	}
	if !slices.Contains(refusedLogins, l.Reason) {
		s.Clients = append(s.Clients, c)
	}
}

type listed struct {
	ID      uint64     `json:"cid"`
	Kind    string     `json:"kind"`
	Name    string     `json:"name"`
	User    string     `json:"authorized_user"`
	Reason  string     `json:"reason"`
	Account string     `json:"account"`
	Started time.Time  `json:"start"`
	Ended   *time.Time `json:"stop"`
}

func (m monitor) connections(ctx context.Context) (read ServerClients, err error) {
	query := url.Values{"auth": {"true"}, "state": {"all"}, "limit": {strconv.Itoa(clientsLimit)}}
	return read, m.ask(ctx, "/connz", query, func(answer io.Reader) error {
		read = ServerClients{}
		return read.take(json.NewDecoder(io.LimitReader(answer, clientsAnswerBound)))
	})
}

// take reads one connection after another: all of them together can be more than the memory of a small pod.
func (s *ServerClients) take(answer *json.Decoder) error {
	opens := func(delimiter json.Delim) error {
		token, err := answer.Token()
		if err == nil && token != delimiter {
			err = errors.New("it has another form")
		}
		return err
	}
	fail := func(err error) error {
		if transport, ok := errors.AsType[net.Error](err); ok {
			return transport
		}
		return fmt.Errorf("%w: %w", errNoList, err)
	}
	if err := opens('{'); err != nil {
		return fail(err)
	}
	listing := false
	for answer.More() {
		key, err := answer.Token()
		if err != nil {
			return fail(err)
		}
		switch key {
		case "server_id":
			err = answer.Decode(&s.ID)
		case "now":
			err = answer.Decode(&s.Now)
		case "connections":
			listing = true
			err = opens('[')
			for err == nil && answer.More() {
				var l listed
				if err = answer.Decode(&l); err == nil {
					s.add(l)
				}
			}
			if err == nil {
				err = opens(']')
			}
		default:
			var rest json.RawMessage
			err = answer.Decode(&rest)
		}
		if err != nil {
			return fail(err)
		}
	}
	if !listing || s.ID == "" || s.Now.IsZero() {
		return errNoList
	}
	if err := opens('}'); err != nil {
		return fail(err)
	}
	return nil
}

func (m monitor) stores(ctx context.Context) (accounts []string, err error) {
	raw, err := m.get(ctx, "/jsz", url.Values{"accounts": {"true"}, "streams": {"true"}})
	if err != nil {
		return nil, err
	}
	var answer struct {
		Accounts []struct {
			Name    string            `json:"name"`
			Streams []json.RawMessage `json:"stream_detail"`
		} `json:"account_details"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, fmt.Errorf("natscensus: %q's /jsz: %w", m.Name, err)
	}
	for _, account := range answer.Accounts {
		if len(account.Streams) > 0 {
			accounts = append(accounts, account.Name)
		}
	}
	slices.Sort(accounts)
	return accounts, nil
}
