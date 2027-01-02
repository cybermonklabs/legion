// Package programclient is the connection with which a program publishes on Envoy's topics or reads them with a
// consumer of its own, where its deployment's program records give it that right (natsgrant.ProgramRights). A
// program that only follows topics needs neither a record nor this package: the command envoy-follow does it.
package programclient

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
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
	dialled, position, why := natsurl.Check(servers)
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

// Consumer is the program's own consumer of topic (natsgrant.ProgramConsumerName). topic is written as the
// program's record names it. publish.Publisher.ProgramConsumer says what it reads and when NATS removes it.
func (c *Client) Consumer(ctx context.Context, topic string) (jetstream.Consumer, error) {
	return c.publisher.ProgramConsumer(ctx, natsgrant.ProgramConsumerName(c.name, topic), topic)
}

// Close ends the connection.
func (c *Client) Close() { c.conn.Close() }
