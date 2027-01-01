package natscensus

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync"

	"github.com/nats-io/nats.go"
)

// ServerIdentity is what one answer says of the server that gave it. ID is drawn at each start of the
// server. Metadata is the server_metadata of the configuration that the server runs.
type ServerIdentity struct {
	ID, Version string
	Metadata    map[string]string
}

// Equal is whether two answers say the same of the server.
func (i ServerIdentity) Equal(other ServerIdentity) bool {
	return i.ID == other.ID && i.Version == other.Version && maps.Equal(i.Metadata, other.Metadata)
}

// ServerAccounts is every account of one server, as the server runs them, and what the server said of
// itself around them: Before with its first answer about accounts, After with its last. Where the last
// says the same as Before and an answer between the two does not, After is that answer's, the last of
// them where there are more. So the accounts are those of one configuration only where After is Equal to
// Before, and may be incomplete where it is not.
//
// Accounts holds, for each account that the server lists, $SYS and $G among them, the account_detail
// of nats-server's ACCOUNTZ, whole.
type ServerAccounts struct {
	Name          string
	Before, After ServerIdentity
	Accounts      map[string]json.RawMessage
}

// ReadAccounts is the accounts of each server that o declares, in the order of o.Servers, read on nc
// as Read reads it, and no connection. It judges neither the accounts nor what a server says of
// itself, and does not read o.Accounts: whoever compares them judges both. It refuses, as Read does, a
// declared server that does not answer or answers twice, an answer from a server that is not declared,
// and one about another account than the one asked for.
//
// Beside a refusal, and beside the end of ctx, it gives what each declared server said of itself as
// far as the read got, without its accounts. It leaves out a server that did not answer at all, or that
// answered twice, so a caller finds a server there by its Name and not by its place.
//
// It asks three times, each time waiting out o.Wait: every server's account list, then every listed
// account of every server at the same time, then the lists again.
func ReadAccounts(ctx context.Context, nc *nats.Conn, o Options) ([]ServerAccounts, error) {
	o, err := o.withDefaults()
	if err != nil {
		return nil, err
	}
	r := reader{nc: nc, o: o, anyAccount: true}
	first, err := r.accountLists(ctx)
	read, errs := make([]ServerAccounts, len(o.Servers)), make([]error, len(o.Servers))
	for i, server := range o.Servers {
		if p, ok := first[server]; ok && !p.twice {
			read[i] = ServerAccounts{Name: server, Before: p.identity, After: p.identity}
		}
	}
	if err != nil {
		return withoutAccounts(read), err
	}
	r.o.seam.beforeEveryAccount()
	var asks sync.WaitGroup
	for i, server := range o.Servers {
		asks.Go(func() { read[i], errs[i] = r.details(ctx, read[i], first[server].accounts) })
	}
	asks.Wait()
	if err := refusalOf(errs); err != nil {
		return withoutAccounts(read), err
	}
	r.o.seam.beforeLastList()
	last, err := r.accountLists(ctx)
	for i := range read {
		switch p, ok := last[read[i].Name]; {
		case p.twice:
			read[i] = ServerAccounts{}
		case ok && !p.identity.Equal(read[i].Before):
			read[i].After = p.identity
		}
	}
	if err != nil {
		return withoutAccounts(read), err
	}
	return read, nil
}

func withoutAccounts(read []ServerAccounts) []ServerAccounts {
	var heard []ServerAccounts
	for _, server := range read {
		if server.Accounts = nil; server.Name != "" {
			heard = append(heard, server)
		}
	}
	return heard
}

func refusalOf(errs []error) error {
	if !slices.ContainsFunc(errs, func(err error) bool { return err != nil && !errors.Is(err, ErrServerSilent) }) {
		return errors.Join(errs...)
	}
	named := slices.Clone(errs)
	for i, err := range named {
		if unanswered, ok := errors.AsType[silent](err); ok {
			named[i] = unanswered.error
		}
	}
	return errors.Join(named...)
}

func (r reader) details(ctx context.Context, read ServerAccounts, accounts []string) (ServerAccounts, error) {
	read.Accounts = map[string]json.RawMessage{}
	var changed *answer
	err := r.eachAccount(ctx, read.Name, accounts, func(account string, a answer) error {
		if !a.identity().Equal(read.Before) {
			if changed == nil || a.after(*changed, read.Before.ID) {
				changed = &a
			}
			return nil
		}
		detail, err := decodeAccountDetail(read.Name, account, a)
		if err != nil {
			return err
		}
		read.Accounts[account] = detail
		return nil
	})
	if _, twice := errors.AsType[repeated](err); twice {
		return ServerAccounts{}, err
	}
	if changed != nil {
		read.After = changed.identity()
	}
	return read, err
}

func (a answer) after(b answer, began string) bool {
	if a.Server.ID == b.Server.ID {
		return a.Server.Seq > b.Server.Seq
	}
	return b.Server.ID == began
}

func (a answer) identity() ServerIdentity {
	return ServerIdentity{ID: a.Server.ID, Version: a.Server.Version, Metadata: a.Server.Metadata}
}
