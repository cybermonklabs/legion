// Package natscensus reads what each declared server of a NATS cluster holds. Read is for the writer
// hold's census: every connection, with the account the server holds it in, the user it
// authenticated as and the name its CONNECT chose, and the graph of every account the server lists,
// its imports, exports and mappings. It reads them through the system account's two PING requests,
// CONNZ and ACCOUNTZ (natsgrant.HoldCensusConnz, natsgrant.HoldCensusAccountz), on a connection the
// auth service admitted under natsgrant.HoldCensus, and returns them as the servers report them: it
// judges no connection, and refuses a census it cannot complete (ErrPartial) rather than return a
// part of one. ReadAccounts is for a comparison of the accounts that each server runs with those of
// the cluster's file, and reads ACCOUNTZ alone.
package natscensus

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	systemAccount = "$SYS"
	globalAccount = "$G"
)

const (
	defaultPageSize = 1024
	defaultOverlap  = 16
)

const restartLimit = 3

// Options are what a census reads, and how.
//
// Servers are the names of the servers the cluster declares, at least one: each must answer, and no
// other server may. Accounts are the accounts it declares, beside which a server may list only $SYS
// and $G.
//
// PageSize is how many connections each CONNZ page asks for, 1024 where it is 0, and at least 2.
// Overlap is how many entries at the end of a page the next page asks again, 16 where it is 0, at
// least 1 and below PageSize, so each page holds the last connection of the page before it.
//
// Wait is how long each request gathers answers, bus.RequestTimeout where it is 0. A PING is
// answered by every server it reaches and no answer says it is the last, so every request waits all
// of it: one for the account list, then, for each server, one per CONNZ page and one for all the
// accounts it lists, which are asked at the same time.
type Options struct {
	Servers, Accounts []string
	PageSize, Overlap int
	Wait              time.Duration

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

type silent struct{ error }

func (s silent) Unwrap() []error { return []error{s.error, ErrServerSilent} }

type repeated struct{ error }

func (r repeated) Unwrap() error { return r.error }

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
// of each account the server listed, all asked at the same time and judged by account name. An
// answer whose server_id is not the one the pass began with, from a server that restarted, a page
// without the last connection of the page before it, or a connection in an account the server's
// account list did not name, starts the server's pass again, from its account list, judged as the
// first was, so an account it gained on a restart or a reload is judged too.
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

// ReadConnections is every connection of each server that o declares, in the order that Census.Connections has, read as Read
// reads them, and no account. It sends natsgrant.HoldCensusConnz alone, so a login with that one right and an inbox is enough.
// It does not read o.Accounts, and judges no account. It asks every server once first, and then each for its pages. It refuses,
// as Read does, a server that does not answer, answers twice or is not declared, and a page that is missing or short.
func ReadConnections(ctx context.Context, nc *nats.Conn, o Options) ([]Connection, error) {
	o, err := o.withDefaults()
	if err != nil {
		return nil, err
	}
	r := reader{nc: nc, o: o, anyAccount: true, connectionsOnly: true}
	passes, err := r.accountLists(ctx)
	if err != nil {
		return nil, err
	}
	var all []Connection
	for _, server := range o.Servers {
		connections, _, err := r.server(ctx, server, passes[server])
		if err != nil {
			return nil, err
		}
		all = append(all, connections...)
	}
	return all, nil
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
	nc              *nats.Conn
	o               Options
	anyAccount      bool
	connectionsOnly bool
}

func (r reader) firstQuestion() string {
	if r.connectionsOnly {
		return natsgrant.HoldCensusConnz
	}
	return natsgrant.HoldCensusAccountz
}

func (r reader) accountsOf(a answer) ([]string, error) {
	if r.connectionsOnly {
		_, err := a.data("CONNZ")
		return nil, err
	}
	return decodeAccountList(a)
}

type pass struct {
	identity ServerIdentity
	accounts []string
	twice    bool
}

func (r reader) accountLists(ctx context.Context) (map[string]pass, error) {
	answers, err := r.ask(ctx, "", r.firstQuestion(), struct{}{})
	passes := make(map[string]pass, len(answers))
	answered := make([]string, 0, len(answers))
	var problems []string
	for _, a := range answers {
		name := a.Server.Name
		answered = append(answered, name)
		if !slices.Contains(r.o.Servers, name) {
			problems = append(problems, strconv.Quote(name)+" is no declared server")
			continue
		}
		if _, again := passes[name]; again {
			problems = append(problems, strconv.Quote(name)+" answered twice")
			passes[name] = pass{twice: true}
			continue
		}
		accounts, malformed := r.accountsOf(a)
		err = cmp.Or(err, malformed)
		passes[name] = pass{identity: a.identity(), accounts: accounts}
	}
	if err != nil {
		return passes, err
	}
	loud := len(problems) > 0
	for _, server := range r.o.Servers {
		p, ok := passes[server]
		switch {
		case !ok:
			problems = append(problems, strconv.Quote(server)+" did not answer")
		case !loud:
			if err := r.undeclared(server, p.accounts); err != nil {
				return passes, err
			}
		}
	}
	if len(problems) > 0 {
		slices.Sort(answered)
		err := fmt.Errorf("%w: the question to every server was answered by %s of the declared %s: %s",
			ErrPartial, quoted(answered), quoted(r.o.Servers), strings.Join(problems, "; "))
		if loud {
			return passes, err
		}
		return passes, silent{err}
	}
	return passes, nil
}

func (r reader) server(ctx context.Context, server string, p pass) ([]Connection, []AccountGraph, error) {
	for restarts := 0; ; {
		connections, err := r.connections(ctx, server, p.identity.ID, p.accounts)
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

func (r reader) accountList(ctx context.Context, server string) (pass, error) {
	a, err := r.one(ctx, server, r.firstQuestion(), accountzRequest{Server: server, ExactMatch: true})
	if err != nil {
		return pass{}, err
	}
	accounts, err := r.accountsOf(a)
	if err != nil {
		return pass{}, err
	}
	return pass{identity: a.identity(), accounts: accounts}, nil
}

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
			if !r.anyAccount && !slices.Contains(accounts, c.Account) {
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

func (r reader) undeclared(server string, accounts []string) error {
	for _, account := range accounts {
		if !r.anyAccount && account != systemAccount && account != globalAccount && !slices.Contains(r.o.Accounts, account) {
			return fmt.Errorf("%w: %q lists the account %q, which is not declared", ErrPartial, server, account)
		}
	}
	return nil
}

func (r reader) accounts(ctx context.Context, server string, p pass) ([]AccountGraph, error) {
	r.o.seam.beforeAccounts(server)
	graphs := make([]AccountGraph, 0, len(p.accounts))
	err := r.eachAccount(ctx, server, p.accounts, func(account string, a answer) error {
		if a.Server.ID != p.identity.ID {
			return restartedAs(server, a.Server.ID, p.identity.ID)
		}
		graph, err := decodeAccountGraph(server, account, a)
		if err != nil {
			return err
		}
		graphs = append(graphs, graph)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return graphs, nil
}

func (r reader) eachAccount(ctx context.Context, server string, accounts []string, take func(account string, a answer) error) error {
	accounts = slices.Sorted(slices.Values(accounts))
	answers, errs := make([]answer, len(accounts)), make([]error, len(accounts))
	var asks sync.WaitGroup
	for i, account := range accounts {
		asks.Go(func() {
			answers[i], errs[i] = r.one(ctx, server, natsgrant.HoldCensusAccountz, accountzRequest{Account: account, Server: server, ExactMatch: true})
		})
	}
	asks.Wait()
	var quiet, loud error
	twice := false
	for i, account := range accounts {
		if unanswered, ok := errors.AsType[silent](errs[i]); ok {
			quiet = cmp.Or(quiet, error(silent{fmt.Errorf("%w about the account %q", unanswered.error, account)}))
			continue
		}
		if _, again := errors.AsType[repeated](errs[i]); again {
			twice = true
		}
		loud = cmp.Or(loud, errs[i])
		if answers[i].Server.Name != "" {
			loud = cmp.Or(loud, take(account, answers[i]))
		}
	}
	if twice {
		return repeated{loud}
	}
	return cmp.Or(loud, quiet)
}

func restartedAs(server, id, began string) error {
	return fmt.Errorf("%w: %q answered as the server %s, and its pass began with %s", errRestarted, server, id, began)
}

func (r reader) one(ctx context.Context, server, subject string, body any) (answer, error) {
	heard, err := r.ask(ctx, server, subject, body)
	answers := make([]answer, 0, len(heard))
	for _, a := range heard {
		if a.Server.Name != server {
			err = cmp.Or(err, fmt.Errorf("%w: %q answered the %s asked of %q", ErrPartial, a.Server.Name, subject, server))
			continue
		}
		answers = append(answers, a)
	}
	switch {
	case len(answers) > 1:
		return answer{}, repeated{cmp.Or(err, fmt.Errorf("%w: %q answered %s %d times", ErrPartial, server, subject, len(answers)))}
	case len(answers) == 1:
		return answers[0], err
	case err != nil:
		return answer{}, err
	}
	return answer{}, silent{fmt.Errorf("%w: %q did not answer %s", ErrPartial, server, subject)}
}

func (r reader) ask(ctx context.Context, server, subject string, body any) ([]answer, error) {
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
	raws, err := r.listen(ctx, sub, subject, nil)
	for err == nil && r.o.seam.owed(server, subject, len(raws)) {
		raws, err = r.listen(ctx, sub, subject, raws)
	}
	answers := make([]answer, 0, len(raws))
	for _, raw := range raws {
		a, malformed := decodeAnswer(raw)
		if malformed != nil {
			err = cmp.Or(err, malformed)
			continue
		}
		answers = append(answers, a)
	}
	return answers, err
}

func (r reader) listen(ctx context.Context, sub *nats.Subscription, subject string, answers [][]byte) ([][]byte, error) {
	wait, cancel := context.WithTimeout(ctx, r.o.Wait)
	defer cancel()
	for {
		msg, err := sub.NextMsgWithContext(wait)
		switch {
		case err == nil:
			answers = append(answers, msg.Data)
		case ctx.Err() != nil:
			return answers, fmt.Errorf("natscensus: %s: %w", subject, ctx.Err())
		case wait.Err() != nil:
			return answers, nil
		default:
			return answers, fmt.Errorf("natscensus: the answers to %s: %w", subject, err)
		}
	}
}

type connzRequest struct {
	Server     string `json:"server_name"`
	ExactMatch bool   `json:"exact_match"`
	Auth       bool   `json:"auth"`
	Offset     int    `json:"offset"`
	Limit      int    `json:"limit"`
}

type accountzRequest struct {
	Account    string `json:"account,omitempty"`
	Server     string `json:"server_name"`
	ExactMatch bool   `json:"exact_match"`
}

type answer struct {
	Server struct {
		Name     string            `json:"name"`
		ID       string            `json:"id"`
		Version  string            `json:"ver"`
		Metadata map[string]string `json:"metadata"`
		Seq      uint64            `json:"seq"`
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

func (a answer) data(what string) (json.RawMessage, error) {
	if a.Error != nil {
		return nil, fmt.Errorf("%w: %q answered %s with the error %d %s", ErrPartial, a.Server.Name, what, a.Error.Code, a.Error.Description)
	}
	return a.Data, nil
}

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
	return accountListOf(a.Server.Name, data)
}

func accountListOf(server string, data []byte) ([]string, error) {
	var accountz struct {
		Accounts []string `json:"accounts"`
	}
	if err := json.Unmarshal(data, &accountz); err != nil {
		return nil, fmt.Errorf("natscensus: %q's account list: %w", server, err)
	}
	return accountz.Accounts, nil
}

func decodeAccountDetail(server, account string, a answer) (json.RawMessage, error) {
	data, err := a.data("ACCOUNTZ")
	if err != nil {
		return nil, err
	}
	return accountDetailOf(server, account, data)
}

func accountDetailOf(server, account string, data []byte) (json.RawMessage, error) {
	var accountz struct {
		Detail json.RawMessage `json:"account_detail"`
	}
	if err := json.Unmarshal(data, &accountz); err != nil {
		return nil, fmt.Errorf("natscensus: %q's ACCOUNTZ: %w", server, err)
	}
	if len(accountz.Detail) == 0 || bytes.Equal(accountz.Detail, []byte("null")) {
		return nil, fmt.Errorf("natscensus: %q's ACCOUNTZ holds no account", server)
	}
	var named struct {
		Name string `json:"account_name"`
	}
	if err := json.Unmarshal(accountz.Detail, &named); err != nil {
		return nil, fmt.Errorf("natscensus: %q's ACCOUNTZ: %w", server, err)
	}
	if named.Name != account {
		return nil, fmt.Errorf("%w: %q answered the ACCOUNTZ of %q with %q's", ErrPartial, server, account, named.Name)
	}
	return accountz.Detail, nil
}

func decodeAccountGraph(server, account string, a answer) (AccountGraph, error) {
	raw, err := decodeAccountDetail(server, account, a)
	if err != nil {
		return AccountGraph{}, err
	}
	var detail struct {
		Imports  []json.RawMessage `json:"imports"`
		Exports  []json.RawMessage `json:"exports"`
		Mappings json.RawMessage   `json:"mappings"`
	}
	if err := json.Unmarshal(raw, &detail); err != nil {
		return AccountGraph{}, fmt.Errorf("natscensus: %q's ACCOUNTZ: %w", server, err)
	}
	mappings, err := decodeMappings(detail.Mappings)
	if err != nil {
		return AccountGraph{}, fmt.Errorf("natscensus: the mappings of %q on %q: %w", account, server, err)
	}
	return AccountGraph{Server: server, Account: account, Imports: detail.Imports, Exports: detail.Exports, Mappings: mappings}, nil
}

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

type seam struct {
	Owed               func(server, subject string, answers int) bool
	BeforePage         func(server string, page int, previous []Connection)
	BeforeAccounts     func(server string)
	Restarted          func(server string)
	BeforeEveryAccount func()
	BeforeLastList     func()
}

func (s seam) owed(server, subject string, answers int) bool {
	return s.Owed != nil && s.Owed(server, subject, answers)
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

func (s seam) beforeEveryAccount() {
	if s.BeforeEveryAccount != nil {
		s.BeforeEveryAccount()
	}
}

func (s seam) beforeLastList() {
	if s.BeforeLastList != nil {
		s.BeforeLastList()
	}
}
