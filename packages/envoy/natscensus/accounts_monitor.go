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
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/redirects"
)

// MonitoredServer is a declared server and the URL of its monitoring port, "" where no address of it is
// known.
type MonitoredServer struct{ Name, URL string }

// ReadMonitoredAccounts gives what ReadAccounts gives, in the order of servers, read from the monitoring
// port of each server. So it signs in nowhere. It asks all servers at the same time, and each request
// waits wait, bus.RequestTimeout where it is 0.
//
// It refuses a server that has no address or does not answer, a URL at which another server answers, an
// answer that is an error, and a server to which one of servers has a route and that is none of them: one
// of another name, or a second one of the same name. Beside a refusal, and beside the end of ctx, it gives
// what ReadAccounts gives there.
//
// On the monitoring port only /varz names the file, and it says when the server last loaded one. So it is
// asked first and last, and a server that loaded a file between the two is read again, unless it names
// another file or has started anew: then After says so.
func ReadMonitoredAccounts(ctx context.Context, servers []MonitoredServer, wait time.Duration) ([]ServerAccounts, error) {
	if len(servers) == 0 {
		return nil, ErrNoServer
	}
	if wait < 0 {
		return nil, fmt.Errorf("natscensus: a wait of %s", wait)
	}
	if wait == 0 {
		wait = bus.RequestTimeout
	}
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := redirects.Refused(&http.Client{Transport: transport})
	read, peers, errs := make([]ServerAccounts, len(servers)), make([][]peer, len(servers)), make([]error, len(servers))
	var asks sync.WaitGroup
	for i, server := range servers {
		asks.Go(func() {
			m := monitor{server, client, wait}
			if read[i], errs[i] = m.accounts(ctx); errs[i] == nil {
				peers[i], errs[i] = m.peers(ctx)
			}
		})
	}
	asks.Wait()
	for _, found := range slices.Compact(slices.SortedFunc(slices.Values(slices.Concat(peers...)), peer.compare)) {
		i := slices.IndexFunc(servers, func(server MonitoredServer) bool { return server.Name == found.Name })
		if i < 0 {
			errs = append(errs, fmt.Errorf("%w: %q is no declared server", ErrPartial, found.Name))
		} else if id := read[i].After.ID; id != "" && id == read[i].Before.ID && id != found.ID {
			errs = append(errs, fmt.Errorf("%w: another server than the one that answered as %q runs under that name", ErrPartial, found.Name))
		}
	}
	if err := refusalOf(errs); err != nil {
		return withoutAccounts(read), err
	}
	return read, nil
}

type monitor struct {
	MonitoredServer
	client *http.Client
	wait   time.Duration
}

type varz struct {
	Name     string            `json:"server_name"`
	ID       string            `json:"server_id"`
	Version  string            `json:"version"`
	Metadata map[string]string `json:"metadata"`
	Loaded   string            `json:"config_load_time"`
}

func (m monitor) accounts(ctx context.Context) (ServerAccounts, error) {
	first, err := m.varz(ctx)
	if err != nil {
		return ServerAccounts{}, err
	}
	for {
		read := ServerAccounts{Name: m.Name, Before: first.identity(), After: first.identity()}
		if read.Accounts, err = m.details(ctx); err != nil {
			return read, err
		}
		last, err := m.varz(ctx)
		if err != nil {
			return read, err
		}
		read.After = last.identity()
		if last.Loaded == first.Loaded || !read.After.Equal(read.Before) {
			return read, nil
		}
		first = last
	}
}

func (v varz) identity() ServerIdentity {
	return ServerIdentity{ID: v.ID, Version: v.Version, Metadata: v.Metadata}
}

func (m monitor) varz(ctx context.Context) (varz, error) {
	var v varz
	raw, err := m.get(ctx, "/varz", nil)
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("natscensus: %q's /varz: %w", m.Name, err)
	}
	if v.Name != m.Name {
		return v, fmt.Errorf("%w: %q answered at the address of %q", ErrPartial, v.Name, m.Name)
	}
	return v, nil
}

func (m monitor) details(ctx context.Context) (map[string]json.RawMessage, error) {
	raw, err := m.get(ctx, "/accountz", nil)
	if err != nil {
		return nil, err
	}
	accounts, err := accountListOf(m.Name, raw)
	if err != nil {
		return nil, err
	}
	details := make(map[string]json.RawMessage, len(accounts))
	for _, account := range slices.Sorted(slices.Values(accounts)) {
		if raw, err = m.get(ctx, "/accountz", url.Values{"acc": {account}}); err != nil {
			return nil, fmt.Errorf("the account %q: %w", account, err)
		}
		if details[account], err = accountDetailOf(m.Name, account, raw); err != nil {
			return nil, err
		}
	}
	return details, nil
}

type peer struct {
	Name string `json:"remote_name"`
	ID   string `json:"remote_id"`
}

func (p peer) compare(other peer) int {
	return cmp.Or(cmp.Compare(p.Name, other.Name), cmp.Compare(p.ID, other.ID))
}

func (m monitor) peers(ctx context.Context) ([]peer, error) {
	raw, err := m.get(ctx, "/routez", nil)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Routes []peer `json:"routes"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, fmt.Errorf("natscensus: %q's /routez: %w", m.Name, err)
	}
	if answer.Routes == nil {
		return nil, fmt.Errorf("%w: %q's /routez lists no routes", ErrPartial, m.Name)
	}
	return answer.Routes, nil
}

func (m monitor) get(ctx context.Context, path string, query url.Values) ([]byte, error) {
	if m.URL == "" {
		return nil, silent{fmt.Errorf("%w: %q has no address", ErrPartial, m.Name)}
	}
	bounded, cancel := clock.Real().WithTimeout(ctx, m.wait)
	defer cancel()
	status, body, err := m.fetch(bounded, strings.TrimSuffix(m.URL, "/")+path+"?"+query.Encode())
	switch {
	case err != nil && ctx.Err() != nil:
		return nil, fmt.Errorf("natscensus: %q's %s: %w", m.Name, path, ctx.Err())
	case err != nil && bounded.Err() != nil:
		return nil, silent{fmt.Errorf("%w: %q did not answer %s within %s", ErrPartial, m.Name, path, m.wait)}
	case err != nil:
		if request, ok := errors.AsType[*url.Error](err); ok {
			err = request.Err
		}
		if connection, ok := errors.AsType[*net.OpError](err); ok {
			err = connection.Err
		}
		return nil, silent{fmt.Errorf("%w: %q did not answer %s: %w", ErrPartial, m.Name, path, err)}
	case status != http.StatusOK:
		return nil, fmt.Errorf("%w: %q answered %s with the status %d", ErrPartial, m.Name, path, status)
	}
	return body, nil
}

func (m monitor) fetch(ctx context.Context, at string) (status int, body []byte, err error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, at, nil)
	if err != nil {
		return 0, nil, err
	}
	answer, err := m.client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = answer.Body.Close() }()
	body, err = io.ReadAll(answer.Body)
	return answer.StatusCode, body, err
}
