//go:build unix

package testnats

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	serversMu sync.Mutex
	servers   = map[string]*Server{}
)

func registerServer(server *Server) {
	registerServerAt(registryKey(server.url), server)
}

func registerServerAt(key string, server *Server) {
	serversMu.Lock()
	defer serversMu.Unlock()
	servers[key] = server
}

func unregisterServer(server *Server) {
	unregisterServerAt(registryKey(server.url), server)
}

func unregisterServerAt(key string, server *Server) {
	serversMu.Lock()
	defer serversMu.Unlock()
	if servers[key] == server {
		delete(servers, key)
	}
}

func registryKey(uri string) string {
	parsed, err := url.Parse(uri)
	if err != nil {
		return ""
	}
	return parsed.Host
}

func ServerAt(uri string) *Server {
	key := registryKey(uri)
	if key == "" {
		return nil
	}
	serversMu.Lock()
	defer serversMu.Unlock()
	return servers[key]
}

type storedConsumer struct {
	AckFloorConsumer, AckFloorStream   uint64
	DeliveredConsumer, DeliveredStream uint64
	Pending                            uint64
}

func AwaitConsumerStored(t testing.TB, conn *natsgo.Conn, stream, consumer string) {
	t.Helper()
	path := consumerStatePath(t, conn, stream, consumer)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("testnats: open JetStream to read consumer %s on stream %s: %v", consumer, stream, err)
	}
	end := boundOf(t)
	last := "no read of the consumer answered"
	until(t, end, fmt.Sprintf("%s to hold the position the server reports for consumer %s", path, consumer), func() (string, bool) {
		info, err := js.ConsumerInfo(stream, consumer, natsgo.MaxWait(end.left()))
		if errors.Is(err, natsgo.ErrConsumerNotFound) || errors.Is(err, natsgo.ErrStreamNotFound) {
			return "the server holds no such consumer", true
		}
		if err != nil {
			if end.bounded && !time.Now().Before(end.end) {
				return fmt.Sprintf("%s; the next read of the consumer had no answer by the end of the wait: %v", last, err), false
			}
			t.Fatalf("testnats: read the info of consumer %s on stream %s: %v", consumer, stream, err)
		}
		want := positionOf(info.AckFloor.Consumer, info.AckFloor.Stream, info.Delivered.Consumer, info.Delivered.Stream, info.NumAckPending)
		found, holds := stateFileHolds(t, path, stream, consumer, want)
		last = found
		return found, holds
	})
}

func stateFileHolds(t testing.TB, path, stream, consumer string, want storedConsumer) (string, bool) {
	t.Helper()
	stored, err := readStoredConsumer(path)
	if errors.Is(err, errStateFileCut) {
		return err.Error(), false
	}
	if err != nil {
		t.Fatalf("testnats: the state file of consumer %s on stream %s: %v", consumer, stream, err)
	}
	return fmt.Sprintf("the file held %+v, the server reports %+v", stored, want), stored == want
}

func positionOf(ackFloorConsumer, ackFloorStream, deliveredConsumer, deliveredStream uint64, pending int) storedConsumer {
	return storedConsumer{
		AckFloorConsumer:  ackFloorConsumer,
		AckFloorStream:    ackFloorStream,
		DeliveredConsumer: deliveredConsumer,
		DeliveredStream:   deliveredStream,
		Pending:           uint64(pending),
	}
}

func (s *Server) awaitConsumersStored(t testing.TB, stream string) {
	t.Helper()
	srv := s.natsServer()
	if srv == nil {
		return
	}
	until(t, boundOf(t), fmt.Sprintf("the state files of the consumers of stream %s to hold the positions the server reports before the cut", stream), func() (string, bool) {
		behind, err := s.consumersNotStored(srv, stream)
		if err != nil {
			return fmt.Sprintf("the consumers of stream %s could not be read: %v", stream, err), false
		}
		if len(behind) == 0 {
			return "every state file holds the position the server reports", true
		}
		return strings.Join(behind, "; "), false
	})
}

func (s *Server) consumersNotStored(srv *natsserver.Server, stream string) ([]string, error) {
	jsz, err := srv.Jsz(&natsserver.JSzOptions{Account: "$G", Streams: true, Consumer: true, Config: true})
	if err != nil {
		return nil, err
	}
	var behind []string
	for _, account := range jsz.AccountDetails {
		if account.Name != "$G" {
			continue
		}
		for _, detail := range account.Streams {
			if detail.Name != stream {
				continue
			}
			for _, info := range detail.Consumer {
				if info.Config != nil && info.Config.MemoryStorage {
					continue
				}
				path := filepath.Join(s.store, "jetstream", "$G", "streams", stream, "obs", info.Name, "o.dat")
				want := positionOf(info.AckFloor.Consumer, info.AckFloor.Stream, info.Delivered.Consumer, info.Delivered.Stream, info.NumAckPending)
				stored, err := readStoredConsumer(path)
				if err != nil {
					behind = append(behind, err.Error())
				} else if stored != want {
					behind = append(behind, fmt.Sprintf("%s holds %+v, the server reports %+v", path, stored, want))
				}
			}
		}
	}
	return behind, nil
}

func consumerStatePath(t testing.TB, conn *natsgo.Conn, stream, consumer string) string {
	t.Helper()
	server, _, account := connectedServer(t, conn)
	return filepath.Join(server.store, "jetstream", account, "streams", stream, "obs", consumer, "o.dat")
}

func ConnAccount(t testing.TB, conn *natsgo.Conn) string {
	t.Helper()
	_, _, account := connectedServer(t, conn)
	return account
}

func AwaitNoSubscription(t testing.TB, conn *natsgo.Conn, subject string) {
	t.Helper()
	_, srv, account := connectedServer(t, conn)
	testwait.Until(t, fmt.Sprintf("the server to hold no subscription on %s in account %s", subject, account), func() (string, bool) {
		held := listSubscriptions(t, srv, account, subject)
		return fmt.Sprintf("%d subscriptions: %v", len(held), held), len(held) == 0
	})
}

func Subscriptions(t testing.TB, conn *natsgo.Conn, subject string) []string {
	t.Helper()
	_, srv, account := connectedServer(t, conn)
	return listSubscriptions(t, srv, account, subject)
}

func listSubscriptions(t testing.TB, srv *natsserver.Server, account, subject string) []string {
	t.Helper()
	listed, err := srv.Subsz(&natsserver.SubszOptions{Subscriptions: true, Account: account, Test: subject})
	if err != nil {
		t.Fatalf("testnats: list the subscriptions on %s: %v", subject, err)
	}
	held := make([]string, 0, len(listed.Subs))
	for _, sub := range listed.Subs {
		held = append(held, fmt.Sprintf("%s (connection %d)", sub.Subject, sub.Cid))
	}
	return held
}

func connectedServer(t testing.TB, conn *natsgo.Conn) (*Server, *natsserver.Server, string) {
	t.Helper()
	connected := conn.ConnectedUrlRedacted()
	key := registryKey(connected)
	if key == "" {
		t.Fatalf("testnats: the connection is connected to %q, which names no server", connected)
	}
	serversMu.Lock()
	server := servers[key]
	serversMu.Unlock()
	if server == nil {
		t.Fatalf("testnats: no server this package started is at %s, the address the connection is connected to", key)
	}
	srv := server.natsServer()
	if srv == nil {
		t.Fatalf("testnats: the server at %s is stopped", key)
	}
	cid, err := conn.GetClientID()
	if err != nil {
		t.Fatalf("testnats: read the connection's client id: %v", err)
	}
	connz, err := srv.Connz(&natsserver.ConnzOptions{CID: cid, Username: true})
	if err != nil {
		t.Fatalf("testnats: read connection %d from the server at %s: %v", cid, key, err)
	}
	if len(connz.Conns) != 1 {
		t.Fatalf("testnats: the server at %s holds %d open connections with client id %d, want the connection's one", key, len(connz.Conns), cid)
	}
	account := connz.Conns[0].Account
	if account == "" {
		account = "$G"
	}
	return server, srv, account
}

var errStateFileCut = errors.New("the file is not whole yet")

func readStoredConsumer(path string) (storedConsumer, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return storedConsumer{}, err
	}
	if len(data) < 2 && (len(data) == 0 || data[0] == 22) {
		return storedConsumer{}, fmt.Errorf("%s holds %d of the 2 bytes of its header, magic 22 and version 2: %w", path, len(data), errStateFileCut)
	}
	if len(data) < 2 || data[0] != 22 || data[1] != 2 {
		return storedConsumer{}, fmt.Errorf("%s does not start with magic 22 and version 2: % x", path, data[:min(len(data), 2)])
	}
	var fields [5]uint64
	rest := data[2:]
	for i := range fields {
		value, n := binary.Uvarint(rest)
		if n == 0 {
			return storedConsumer{}, fmt.Errorf("%s ends before field %d of 5 does: %w", path, i+1, errStateFileCut)
		}
		if n < 0 {
			return storedConsumer{}, fmt.Errorf("%s: field %d of 5 is not an unsigned varint", path, i+1)
		}
		fields[i], rest = value, rest[n:]
	}
	return storedConsumer{
		AckFloorConsumer:  fields[0],
		AckFloorStream:    fields[1],
		DeliveredConsumer: fields[2],
		DeliveredStream:   fields[3],
		Pending:           fields[4],
	}, nil
}
