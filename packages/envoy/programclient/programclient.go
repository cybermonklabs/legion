// Package programclient is the connection with which a program publishes on Envoy's topics, where its
// deployment's program records give it that right (natsgrant.ProgramRights). A program reads topics by following
// them, for which it needs neither a record nor this package: the command envoy-follow does it.
package programclient

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/envoy/program"
	"github.com/sjawhar/envoy/publish"
)

// Client is one connection of one program. It is safe for concurrent use.
type Client struct {
	name      string
	conn      *nats.Conn
	publisher *publish.Publisher
}

// Connect signs in at one of servers, those on which the notification stream stands, as the program whose
// token tokens reads. The Client signs in again before each login ends and after each loss of its connection,
// so a right that the program gets or loses counts from the next sign-in on. options are applied before the
// Client's own.
func Connect(servers []string, tokens natscred.TokenReader, options ...nats.Option) (*Client, error) {
	if list := slices.IndexFunc(servers, func(server string) bool { return strings.Contains(server, ",") }); list >= 0 {
		return nil, fmt.Errorf("programclient: the address %d of %d holds a comma, which the NATS client reads as a list: give each server an address of its own, and write a comma in a credential as %%2C", list+1, len(servers))
	}
	dialled, position, why := natsurl.CheckEntries(servers)
	switch {
	case why != "":
		return nil, fmt.Errorf("programclient: the address %d of %d: %s", position, len(servers), why)
	case len(dialled) == 0:
		return nil, errors.New("programclient: no address of a message server is given")
	}
	token, err := tokens.Read()
	if err != nil {
		return nil, fmt.Errorf("programclient: read the program's token: %w", err)
	}
	issuer, account, err := natscred.IssuerAndAccount(token)
	if err != nil {
		return nil, fmt.Errorf("programclient: %w", err)
	}
	name, err := program.Name(issuer, account)
	if err != nil {
		return nil, fmt.Errorf("programclient: %w", err)
	}
	contextID, err := program.Rights(name).ContextID(name)
	if err != nil {
		return nil, fmt.Errorf("programclient: %w", err)
	}
	replies, err := native.SessionServiceReplyPrefix(name, contextID)
	if err != nil {
		return nil, fmt.Errorf("programclient: %w", err)
	}
	credential, keeper := natscred.Program(tokens)
	own := []nats.Option{credential, nats.CustomInboxPrefix(replies), nats.IgnoreDiscoveredServers()}
	if slices.ContainsFunc(dialled, natsurl.AsksForTLS) {
		own = append(own, nats.Secure())
	}
	conn, err := natsconn.Connect(strings.Join(dialled, ","), slices.Concat([]nats.Option{nats.Name(name), nats.MaxReconnects(-1)}, options, own)...)
	if err != nil {
		return nil, fmt.Errorf("programclient: %s cannot sign in: %w", account, natsconn.ConnectionError(err))
	}
	publisher, err := publish.New(conn, publish.Options{})
	if err != nil {
		conn.Close()
		return nil, err
	}
	go keeper.Keep(context.Background(), conn)
	return &Client{name: name, conn: conn, publisher: publisher}, nil
}

// Name is the program's name in Envoy (program.Name).
func (c *Client) Name() string { return c.name }

// Publish stores m in the notification stream (publish.Publisher.StoredProgram).
func (c *Client) Publish(ctx context.Context, m publish.ProgramMessage) (publish.Stored, error) {
	return c.publisher.StoredProgram(ctx, m)
}

// Close ends the connection.
func (c *Client) Close() { c.conn.Close() }
