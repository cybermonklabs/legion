// Package natscensus reads what each declared server of a NATS cluster holds, for the writer
// hold's census: every connection, with the account the server holds it in, the user it
// authenticated as and the name its CONNECT chose, and the graph of every account the server lists,
// its imports, exports and mappings. It reads them through the system account's two PING requests,
// CONNZ and ACCOUNTZ (natsgrant.HoldCensusConnz, natsgrant.HoldCensusAccountz), on a connection the
// auth service admitted under natsgrant.HoldCensus, and returns them as the servers report them: it
// judges no connection, and refuses a census it cannot complete (ErrPartial) rather than return a
// part of one.
package natscensus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// The two accounts every server lists beside those a configuration declares: nats-server's system
// account and its global account, which CONNZ names no account for.
const (
	systemAccount = "$SYS"
	globalAccount = "$G"
)

// defaultPageSize is nats-server's own CONNZ page (DefaultConnListSize), and defaultOverlap how many
// entries at the end of a page the next page asks again where Options names neither.
const (
	defaultPageSize = 1024
	defaultOverlap  = 16
)

// restartLimit is the number of times one server's pass starts again at which the census refuses:
// a server that keeps restarting, or whose connection list keeps shifting under its pages, gives no
// census.
const restartLimit = 3

// Options are what a census reads, and how.
type Options struct {
	// Servers are the names of the servers the cluster declares, at least one: each must answer, and
	// no other server may. Accounts are the accounts it declares, beside which a server may list only
	// $SYS and $G.
	Servers, Accounts []string
	// PageSize is how many connections each CONNZ page asks for, 1024 where it is 0, and at least 2.
	// Overlap is how many entries at the end of a page the next page asks again, 16 where it is 0,
	// at least 1 and below PageSize, so each page holds the last connection of the page before it.
	PageSize, Overlap int
	// Wait is how long each request gathers answers, bus.RequestTimeout where it is 0. A PING is
	// answered by every server it reaches and no answer says it is the last, so every request waits
	// all of it: one for the account list, then, for each server, one per CONNZ page and one per
	// account it lists.
	Wait time.Duration

	seam seam
}

// Connection is one connection a server holds, as its CONNZ answer, asked with auth on, reports it.
// Account is the account the server holds it in, $G where the answer names none, since CONNZ leaves
// the global account out. AuthorizedUser is the user it authenticated as, as reported: a static
// nkey user's public key, the name the auth service signed for a user it admitted, "" where the
// answer names none, and, while its authentication has not ended, whatever the server reports
// then. ClientName is the name its CONNECT chose, which proves nothing.
type Connection struct {
	Server                              string
	CID                                 uint64
	Account, AuthorizedUser, ClientName string
}

// AccountGraph is one account as one server's ACCOUNTZ reports it live, which can differ from what
// its configuration declares: each import and export as the server wrote it, the imports the system
// account gives every account among them, and its mappings by source.
type AccountGraph struct {
	Server, Account  string
	Imports, Exports []json.RawMessage
	Mappings         []Mapping
}

// Mapping is one subject mapping of an account: its source, and its destinations in the server's
// order.
type Mapping struct {
	Source       string
	Destinations []Destination
}

// Destination is one destination of a mapping, as nats-server's MapDest holds it. The server keeps
// a list of destinations with no cluster and one for each cluster a destination is scoped to, each
// completed to 100 with the source subject and held as cumulative weights, so a destination's
// Weight is not the share its configuration gave it.
type Destination struct {
	Subject string `json:"subject"`
	Weight  uint8  `json:"weight"`
	Cluster string `json:"cluster,omitempty"`
}

// Census is what each declared server reported: its connections, by server in Options.Servers'
// order, then by rising connection id, and the graphs of the accounts it lists, by server, then by
// account name.
type Census struct {
	Connections []Connection
	Accounts    []AccountGraph
}

// ErrPartial refuses a census that would leave something out or take one server's answer for
// another's: a server that is not declared or an account that is not, a declared server that does
// not answer or answers twice, an answer from a server other than the one asked, a short page, or a
// server whose pass started again restartLimit times. The error that wraps it names which.
var ErrPartial = errors.New("natscensus: the census is partial")

// ErrNoServer refuses options that declare no server. A census owes an answer only to each
// declared server, so with none declared, one that heard no answer at all would read as complete.
var ErrNoServer = errors.New("natscensus: no server is declared, so a census that heard no answer would read as complete")

// ErrServerSilent marks, beside ErrPartial, a refusal whose every problem is a declared server that
// did not answer within the wait. Such a server can be one that answers later than the wait; the
// refusal stands all the same.
var ErrServerSilent = errors.New("natscensus: a declared server did not answer")

// silent is a refusal that also matches ErrServerSilent, with err's text.
type silent struct{ error }

func (s silent) Unwrap() []error { return []error{s.error, ErrServerSilent} }

// errRestarted is an answer after which a server's pass starts again: one whose server_id is not
// the one the pass began with, from a server that restarted and whose connection ids began again,
// a page without the last connection of the page before it, from a list that shifted under the
// pass, or a connection in an account the account list the pass began with does not name, from a
// reload that added the account and kept the server_id.
var errRestarted = errors.New("the pass starts again")

// Read is the census of the servers o declares, read on nc, a connection in the system account
// whose inbox prefix is natsgrant.HoldCensusInbox, under natsgrant.HoldCensus. It sends only
// natsgrant.HoldCensusAccountz and natsgrant.HoldCensusConnz, and refuses options that declare no
// server, or that it cannot page by, before it sends anything.
//
// It asks every server's account list first, once: each declared server must answer it once, and
// no other server, and each list may name only declared accounts, $SYS and $G. Then, for each
// declared server in turn, its pass: its CONNZ, asked of it by name with exact_match, without which
// nats-server matches the name as a substring of another's, and with auth, without which it reports
// neither the account nor the authorized user, in pages of rising connection id that each begin
// Overlap entries before the page before them ended, until a page ends at the total; then the graph
// of each account the server listed. An answer whose server_id is not the one the pass began with,
// from a server that restarted, a page without the last connection of the page before it, or a
// connection in an account the server's account list did not name, starts the server's pass again,
// from its account list, judged as the first was, so an account it gained on a restart or a reload
// is judged too.
func Read(ctx context.Context, nc *nats.Conn, o Options) (Census, error) {
	o, err := o.withDefaults()
	if err != nil {
		return Census{}, err
	}
	r := reader{nc: nc, o: o}
	passes, err := r.accountLists(ctx)
	if err != nil {
		return Census{}, err
	}
	var census Census
	for _, server := range o.Servers {
		connections, graphs, err := r.server(ctx, server, passes[server])
		if err != nil {
			return Census{}, err
		}
		census.Connections = append(census.Connections, connections...)
		census.Accounts = append(census.Accounts, graphs...)
	}
	return census, nil
}

func (o Options) withDefaults() (Options, error) {
	if o.PageSize == 0 {
		o.PageSize = defaultPageSize
	}
	if o.Overlap == 0 {
		o.Overlap = defaultOverlap
	}
	if o.Wait == 0 {
		o.Wait = bus.RequestTimeout
	}
	switch {
	case len(o.Servers) == 0:
		return o, ErrNoServer
	case o.PageSize < 2:
		return o, fmt.Errorf("natscensus: a page of %d connections cannot repeat the last of the page before and move on", o.PageSize)
	case o.Overlap < 1 || o.Overlap >= o.PageSize:
		return o, fmt.Errorf("natscensus: an overlap of %d is not from 1 to one below the page of %d", o.Overlap, o.PageSize)
	case o.Wait < 0:
		return o, fmt.Errorf("natscensus: a wait of %s", o.Wait)
	}
	return o, nil
}

type reader struct {
	nc *nats.Conn
	o  Options
}

// pass is what a server's pass begins with: the server_id and the accounts of the server's account
// list.
type pass struct {
	id       string
	accounts []string
}

// accountLists asks every server's account list, unfiltered, and returns the pass each declared
// server begins with, by the name it answered in. An answer from a server that is not declared, or
// a server's second answer, refuses the census whatever the lists hold. Otherwise each list is
// judged against the declared accounts (undeclared) before a declared server that did not answer
// refuses it as a silent server, so that a refusal marked ErrServerSilent never stands in for one
// that is not.
func (r reader) accountLists(ctx context.Context) (map[string]pass, error) {
	raws, err := r.ask(ctx, natsgrant.HoldCensusAccountz, struct{}{})
	if err != nil {
		return nil, err
	}
	passes := make(map[string]pass, len(raws))
	answered := make([]string, 0, len(raws))
	var problems []string
	for _, raw := range raws {
		a, err := decodeAnswer(raw)
		if err != nil {
			return nil, err
		}
		name := a.Server.Name
		answered = append(answered, name)
		if !slices.Contains(r.o.Servers, name) {
			problems = append(problems, strconv.Quote(name)+" is no declared server")
			continue
		}
		if _, twice := passes[name]; twice {
			problems = append(problems, strconv.Quote(name)+" answered twice")
			continue
		}
		accounts, err := decodeAccountList(a)
		if err != nil {
			return nil, err
		}
		passes[name] = pass{id: a.Server.ID, accounts: accounts}
	}
	loud := len(problems) > 0
	for _, server := range r.o.Servers {
		p, ok := passes[server]
		switch {
		case !ok:
			problems = append(problems, strconv.Quote(server)+" did not answer")
		case !loud:
			if err := r.undeclared(server, p.accounts); err != nil {
				return nil, err
			}
		}
	}
	if len(problems) > 0 {
		slices.Sort(answered)
		err := fmt.Errorf("%w: the account list was answered by %s of the declared %s: %s",
			ErrPartial, quoted(answered), quoted(r.o.Servers), strings.Join(problems, "; "))
		if loud {
			return nil, err
		}
		return nil, silent{err}
	}
	return passes, nil
}

// server is server's pass, which begins as p, started again from the server's account list after
// each errRestarted answer. A list the pass starts again from is judged before its first CONNZ, so
// that a server falling silent in that pass cannot leave an undeclared account unjudged.
func (r reader) server(ctx context.Context, server string, p pass) ([]Connection, []AccountGraph, error) {
	for restarts := 0; ; {
		connections, err := r.connections(ctx, server, p.id, p.accounts)
		var graphs []AccountGraph
		if err == nil {
			graphs, err = r.accounts(ctx, server, p)
		}
		switch {
		case err == nil:
			return connections, graphs, nil
		case !errors.Is(err, errRestarted):
			return nil, nil, err
		}
		restarts++
		r.o.seam.restarted(server)
		if restarts == restartLimit {
			return nil, nil, fmt.Errorf("%w: %q's pass started again %d times, the last as %v", ErrPartial, server, restarts, err)
		}
		if p, err = r.accountList(ctx, server); err != nil {
			return nil, nil, err
		}
		if err := r.undeclared(server, p.accounts); err != nil {
			return nil, nil, err
		}
	}
}

// accountList is server's account list, asked of it alone, which a pass that starts again begins
// with.
func (r reader) accountList(ctx context.Context, server string) (pass, error) {
	a, err := r.one(ctx, server, natsgrant.HoldCensusAccountz, accountzRequest{Server: server, ExactMatch: true})
	if err != nil {
		return pass{}, err
	}
	accounts, err := decodeAccountList(a)
	if err != nil {
		return pass{}, err
	}
	return pass{id: a.Server.ID, accounts: accounts}, nil
}

// connections is server's CONNZ, in pages, each answered by the server whose server_id is id. A
// page lists from offset on, so a connection that closes before the page is read shifts the
// connections after it toward the page before, past which they would go unread: a page that does
// not hold the last connection of the page before it starts the pass again. A reload that adds an
// account keeps the server_id, so a connection in an account outside accounts, the server's account
// list the pass began with, starts the pass again too, and the list asked again judges the account.
func (r reader) connections(ctx context.Context, server, id string, accounts []string) ([]Connection, error) {
	var listed, previous []Connection
	seen := map[uint64]bool{}
	for page, offset := 0, 0; ; page++ {
		r.o.seam.beforePage(server, page, previous)
		a, err := r.one(ctx, server, natsgrant.HoldCensusConnz,
			connzRequest{Server: server, ExactMatch: true, Auth: true, Offset: offset, Limit: r.o.PageSize})
		if err != nil {
			return nil, err
		}
		if a.Server.ID != id {
			return nil, restartedAs(server, a.Server.ID, id)
		}
		p, err := decodeConnz(server, a)
		if err != nil {
			return nil, err
		}
		if len(previous) > 0 {
			last := previous[len(previous)-1].CID
			if !slices.ContainsFunc(p.connections, func(c Connection) bool { return c.CID == last }) {
				return nil, fmt.Errorf("%w: %q's page at %d does not hold connection %d, the last of the page before", errRestarted, server, offset, last)
			}
		}
		if len(p.connections) != p.count || (p.count < r.o.PageSize && offset+p.count != p.total) {
			return nil, fmt.Errorf("%w: %q's page at %d is short: it lists %d connections, says it holds %d, of %d",
				ErrPartial, server, offset, len(p.connections), p.count, p.total)
		}
		for _, c := range p.connections {
			if !slices.Contains(accounts, c.Account) {
				return nil, fmt.Errorf("%w: %q holds connection %d in the account %q, which its account list does not name", errRestarted, server, c.CID, c.Account)
			}
			if !seen[c.CID] {
				seen[c.CID] = true
				listed = append(listed, c)
			}
		}
		if offset+p.count == p.total {
			return listed, nil
		}
		previous = p.connections
		offset += p.count - r.o.Overlap
	}
}

// undeclared refuses server's account list where it names an account the census does not declare,
// beside $SYS and $G.
func (r reader) undeclared(server string, accounts []string) error {
	for _, account := range accounts {
		if account != systemAccount && account != globalAccount && !slices.Contains(r.o.Accounts, account) {
			return fmt.Errorf("%w: %q lists the account %q, which is not declared", ErrPartial, server, account)
		}
	}
	return nil
}

// accounts is the graph of each account of p's list, by name, each answered by the server whose
// server_id the pass began with.
func (r reader) accounts(ctx context.Context, server string, p pass) ([]AccountGraph, error) {
	r.o.seam.beforeAccounts(server)
	graphs := make([]AccountGraph, 0, len(p.accounts))
	for _, account := range slices.Sorted(slices.Values(p.accounts)) {
		a, err := r.one(ctx, server, natsgrant.HoldCensusAccountz, accountzRequest{Account: account, Server: server, ExactMatch: true})
		if err != nil {
			return nil, err
		}
		if a.Server.ID != p.id {
			return nil, restartedAs(server, a.Server.ID, p.id)
		}
		graph, err := decodeAccountGraph(server, a)
		if err != nil {
			return nil, err
		}
		if graph.Account != account {
			return nil, fmt.Errorf("%w: %q answered the ACCOUNTZ of %q with %q's", ErrPartial, server, account, graph.Account)
		}
		graphs = append(graphs, graph)
	}
	return graphs, nil
}

func restartedAs(server, id, began string) error {
	return fmt.Errorf("%w: %q answered as the server %s, and its pass began with %s", errRestarted, server, id, began)
}

// one is server's one answer to the request subject of body, which names server: another server's
// answer, none and two each refuse the census.
func (r reader) one(ctx context.Context, server, subject string, body any) (answer, error) {
	raws, err := r.ask(ctx, subject, body)
	if err != nil {
		return answer{}, err
	}
	answers := make([]answer, 0, len(raws))
	for _, raw := range raws {
		a, err := decodeAnswer(raw)
		if err != nil {
			return answer{}, err
		}
		if a.Server.Name != server {
			return answer{}, fmt.Errorf("%w: %q answered the %s asked of %q", ErrPartial, a.Server.Name, subject, server)
		}
		answers = append(answers, a)
	}
	switch len(answers) {
	case 1:
		return answers[0], nil
	case 0:
		return answer{}, silent{fmt.Errorf("%w: %q did not answer %s", ErrPartial, server, subject)}
	}
	return answer{}, fmt.Errorf("%w: %q answered %s %d times", ErrPartial, server, subject, len(answers))
}

// ask sends the request subject, with body as JSON, to every server it reaches, and returns each
// answer that comes within the wait.
func (r reader) ask(ctx context.Context, subject string, body any) ([][]byte, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	inbox := r.nc.NewInbox()
	sub, err := r.nc.SubscribeSync(inbox)
	if err != nil {
		return nil, fmt.Errorf("natscensus: subscribe the answers to %s: %w", subject, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := r.nc.PublishRequest(subject, inbox, data); err != nil {
		return nil, fmt.Errorf("natscensus: send %s: %w", subject, err)
	}
	wait, cancel := context.WithTimeout(ctx, r.o.Wait)
	defer cancel()
	var answers [][]byte
	for {
		msg, err := sub.NextMsgWithContext(wait)
		switch {
		case err == nil:
			answers = append(answers, msg.Data)
		case ctx.Err() != nil:
			return nil, fmt.Errorf("natscensus: %s: %w", subject, ctx.Err())
		case wait.Err() != nil:
			return answers, nil
		default:
			return nil, fmt.Errorf("natscensus: the answers to %s: %w", subject, err)
		}
	}
}

// connzRequest is a CONNZ request of one server (nats-server's ConnzEventOptions) for a page of its
// connections in the default order, by rising connection id.
type connzRequest struct {
	Server     string `json:"server_name"`
	ExactMatch bool   `json:"exact_match"`
	Auth       bool   `json:"auth"`
	Offset     int    `json:"offset"`
	Limit      int    `json:"limit"`
}

// accountzRequest is an ACCOUNTZ request of one server (AccountzEventOptions): its account list,
// or, naming Account, that account's graph.
type accountzRequest struct {
	Account    string `json:"account,omitempty"`
	Server     string `json:"server_name"`
	ExactMatch bool   `json:"exact_match"`
}

// answer is a server's answer to a system request (nats-server's ServerAPIResponse): the server
// that answered, its data, or the error it answered in place of data.
type answer struct {
	Server struct {
		Name string `json:"name"`
		ID   string `json:"id"`
	} `json:"server"`
	Data  json.RawMessage `json:"data"`
	Error *struct {
		Code        int    `json:"code"`
		Description string `json:"description"`
	} `json:"error"`
}

func decodeAnswer(raw []byte) (answer, error) {
	var a answer
	if err := json.Unmarshal(raw, &a); err != nil {
		return answer{}, fmt.Errorf("natscensus: an answer that is no server's: %w", err)
	}
	return a, nil
}

// data is a's data: a server that answered what with an error leaves the census partial.
func (a answer) data(what string) (json.RawMessage, error) {
	if a.Error != nil {
		return nil, fmt.Errorf("%w: %q answered %s with the error %d %s", ErrPartial, a.Server.Name, what, a.Error.Code, a.Error.Description)
	}
	return a.Data, nil
}

// connzPage is one CONNZ page: its connections, how many it says it holds, and how many the server
// holds in all.
type connzPage struct {
	connections  []Connection
	count, total int
}

func decodeConnz(server string, a answer) (connzPage, error) {
	data, err := a.data("CONNZ")
	if err != nil {
		return connzPage{}, err
	}
	var connz struct {
		Count       int `json:"num_connections"`
		Total       int `json:"total"`
		Connections []struct {
			CID            uint64 `json:"cid"`
			Account        string `json:"account"`
			AuthorizedUser string `json:"authorized_user"`
			Name           string `json:"name"`
		} `json:"connections"`
	}
	if err := json.Unmarshal(data, &connz); err != nil {
		return connzPage{}, fmt.Errorf("natscensus: %q's CONNZ: %w", server, err)
	}
	p := connzPage{count: connz.Count, total: connz.Total, connections: make([]Connection, 0, len(connz.Connections))}
	for _, c := range connz.Connections {
		account := c.Account
		if account == "" {
			account = globalAccount
		}
		p.connections = append(p.connections, Connection{Server: server, CID: c.CID, Account: account, AuthorizedUser: c.AuthorizedUser, ClientName: c.Name})
	}
	return p, nil
}

func decodeAccountList(a answer) ([]string, error) {
	data, err := a.data("ACCOUNTZ")
	if err != nil {
		return nil, err
	}
	var accountz struct {
		Accounts []string `json:"accounts"`
	}
	if err := json.Unmarshal(data, &accountz); err != nil {
		return nil, fmt.Errorf("natscensus: %q's account list: %w", a.Server.Name, err)
	}
	return accountz.Accounts, nil
}

func decodeAccountGraph(server string, a answer) (AccountGraph, error) {
	data, err := a.data("ACCOUNTZ")
	if err != nil {
		return AccountGraph{}, err
	}
	var accountz struct {
		Account *struct {
			Name     string            `json:"account_name"`
			Imports  []json.RawMessage `json:"imports"`
			Exports  []json.RawMessage `json:"exports"`
			Mappings json.RawMessage   `json:"mappings"`
		} `json:"account_detail"`
	}
	if err := json.Unmarshal(data, &accountz); err != nil {
		return AccountGraph{}, fmt.Errorf("natscensus: %q's ACCOUNTZ: %w", server, err)
	}
	detail := accountz.Account
	if detail == nil {
		return AccountGraph{}, fmt.Errorf("natscensus: %q's ACCOUNTZ holds no account", server)
	}
	mappings, err := decodeMappings(detail.Mappings)
	if err != nil {
		return AccountGraph{}, fmt.Errorf("natscensus: the mappings of %q on %q: %w", detail.Name, server, err)
	}
	return AccountGraph{Server: server, Account: detail.Name, Imports: detail.Imports, Exports: detail.Exports, Mappings: mappings}, nil
}

// decodeMappings reads an ACCOUNTZ answer's mappings (nats-server's ExtMap) strictly, so a
// destination that is not a MapDest is refused rather than read as another, and sorts them by
// source.
func decodeMappings(raw json.RawMessage) ([]Mapping, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var bySource map[string][]Destination
	if err := decoder.Decode(&bySource); err != nil {
		return nil, err
	}
	mappings := make([]Mapping, 0, len(bySource))
	for _, source := range slices.Sorted(maps.Keys(bySource)) {
		mappings = append(mappings, Mapping{Source: source, Destinations: bySource[source]})
	}
	return mappings, nil
}

func quoted(names []string) string {
	q := make([]string, len(names))
	for i, name := range names {
		q[i] = strconv.Quote(name)
	}
	return strings.Join(q, ", ")
}

// seam is where a test of this package acts between the requests of a server's pass and sees a
// pass start again (export_test.go). Every other caller leaves it zero, which does nothing.
type seam struct {
	// BeforePage runs before page of server's pass is asked, the first page 0, with the page
	// before it.
	BeforePage func(server string, page int, previous []Connection)
	// BeforeAccounts runs before the graphs of the accounts server lists are read.
	BeforeAccounts func(server string)
	// Restarted runs as server's pass starts again.
	Restarted func(server string)
}

func (s seam) beforePage(server string, page int, previous []Connection) {
	if s.BeforePage != nil {
		s.BeforePage(server, page, previous)
	}
}

func (s seam) beforeAccounts(server string) {
	if s.BeforeAccounts != nil {
		s.BeforeAccounts(server)
	}
}

func (s seam) restarted(server string) {
	if s.Restarted != nil {
		s.Restarted(server)
	}
}
