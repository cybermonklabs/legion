package advisorystore

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"log/slog"
	"math/big"
	"net"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"golang.org/x/crypto/chacha20poly1305"
)

// A batch tracer sees the opening T0 argument before pgx calls its rewriter. Walking that
// argument must not reach the part's context or takes, even while the context's value changes.
func TestAnOpeningClockArgumentReachesNoPartContextState(t *testing.T) {
	t.Parallel()
	texts := [2]string{"live context text", "another live context text"}
	data := [2][]byte{[]byte("live context bytes"), []byte("other live context bytes")}
	live := &struct {
		slice []string
		table map[string][]byte
	}{
		slice: []string{texts[0]},
		table: map[string][]byte{"context-map-key": data[0]},
	}
	type contextKey struct{}
	ctx := context.WithValue(context.Background(), contextKey{}, live)
	var batch pgx.Batch
	var locks Batch
	locks.Queue(&batch, LockIssueRank("OPENING-CLOCK-CONTEXT"))
	sender := &openingClockSender{}
	locks.Send(ctx, sender, &batch)
	opening := sender.opening
	if opening.SQL != clockSQL {
		t.Fatalf("the opening query is %q, want the T0 statement %q", opening.SQL, clockSQL)
	}
	if len(opening.Arguments) != 1 {
		t.Fatalf("the opening T0 has %d arguments, want one rewriter", len(opening.Arguments))
	}

	// Match storetest.heldBytes, including unexported fields and pointer cycles, without
	// importing storetest (which imports the store that uses this package).
	var heldBytes func(reflect.Value, map[uintptr]struct{}) int
	heldBytes = func(value reflect.Value, seen map[uintptr]struct{}) int {
		switch value.Kind() {
		case reflect.String:
			return value.Len()
		case reflect.Pointer:
			if value.IsNil() {
				return 0
			}
			if _, read := seen[value.Pointer()]; read {
				return 0
			}
			seen[value.Pointer()] = struct{}{}
			return heldBytes(value.Elem(), seen)
		case reflect.Interface:
			if value.IsNil() {
				return 0
			}
			return heldBytes(value.Elem(), seen)
		case reflect.Slice, reflect.Array:
			if value.Type().Elem().Kind() == reflect.Uint8 {
				return value.Len()
			}
			bytes := 0
			for index := range value.Len() {
				bytes += heldBytes(value.Index(index), seen)
			}
			return bytes
		case reflect.Map:
			bytes := 0
			for entry := value.MapRange(); entry.Next(); {
				bytes += heldBytes(entry.Key(), seen) + heldBytes(entry.Value(), seen)
			}
			return bytes
		case reflect.Struct:
			bytes := 0
			for index := range value.NumField() {
				bytes += heldBytes(value.Field(index), seen)
			}
			return bytes
		}
		return 0
	}
	argumentBytes := func() int {
		bytes := 0
		for _, arg := range opening.Arguments {
			bytes += heldBytes(reflect.ValueOf(arg), map[uintptr]struct{}{})
		}
		return bytes
	}
	if bytes := argumentBytes(); bytes != 0 {
		t.Fatalf("the opening T0 arguments reach %d string/byte bytes, want none from the part's context or takes", bytes)
	}
	if _, ok := opening.Arguments[0].(pgx.QueryRewriter); !ok {
		t.Errorf("the opening T0 argument is %T, want a pgx.QueryRewriter", opening.Arguments[0])
	}

	started, stop, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		close(stop)
		testwait.Receive(t, "the context value's mutator to stop", stopped)
	})
	go func() {
		defer close(stopped)
		close(started)
		for index := 0; ; index ^= 1 {
			select {
			case <-stop:
				return
			default:
			}
			live.slice[0] = texts[index]
			live.table["context-map-key"] = data[index]
			runtime.Gosched()
		}
	}()
	testwait.Receive(t, "the context value's mutator to start", started)
	bytes := 0
	for range 100 {
		bytes += argumentBytes()
		runtime.Gosched()
	}
	if bytes != 0 {
		t.Errorf("the opening T0 arguments reach %d string/byte bytes while the context changes, want none", bytes)
	}
}

// openingClockSender records the opening query before pgx rewriting, without sending it.
type openingClockSender struct{ opening *pgx.QueuedQuery }

func (s *openingClockSender) SendBatch(_ context.Context, batch *pgx.Batch) pgx.BatchResults {
	s.opening = batch.QueuedQueries[0]
	return nil
}

// A frontend part's S is its first write after the latest response read. A second write before
// any answer keeps S; a response then permits the next write to advance it. This test drives the
// frontend built by TraceConn's hooks over a loopback socket, with no preceding capture to reuse.
func TestAPartsSIsItsFrontendsFirstWriteSinceItsLatestRead(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	config, err := pgx.ParseConfig("postgres://" + listener.Addr().String() + "/?sslmode=disable")
	must(t, err)
	TraceConn(config)
	dialed, err := config.DialFunc(t.Context(), "tcp", listener.Addr().String())
	must(t, err)
	t.Cleanup(func() { _ = dialed.Close() })
	server, err := listener.Accept()
	must(t, err)
	t.Cleanup(func() { _ = server.Close() })
	conn, err := config.AfterNetConnect(t.Context(), &config.Config, dialed)
	must(t, err)
	frontend := config.BuildFrontend(conn, conn)
	clock := writeClockOf(conn)
	if clock == nil {
		t.Fatal("the connection whose frontend TraceConn built has no write clock")
	}
	part := clock.arm()
	backend := pgproto3.NewBackend(server, server)
	answer := func() {
		t.Helper()
		backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		must(t, backend.Flush())
		_, err := frontend.Receive()
		must(t, err)
	}
	write := func(sql string) (began, ended time.Time) {
		t.Helper()
		frontend.Send(&pgproto3.Query{String: sql})
		began = time.Now()
		must(t, frontend.Flush())
		return began, time.Now()
	}

	answer()
	if !clock.firstWrite(part).IsZero() {
		t.Fatal("the write clock has a reading before the frontend's first write; want none")
	}
	began, ended := write(`select 1`)
	first := clock.firstWrite(part)
	if first.IsZero() {
		t.Fatal("the write clock has no reading after the frontend's first write")
	}
	if first.Before(began) || first.After(ended) {
		t.Fatalf("S is %v after the start of the turn's first write, which took %v; want it inside that write", first.Sub(began), ended.Sub(began))
	}
	// The second write starts on a later reading of the clock than the first, so S would move if
	// that write set it.
	for !time.Now().After(first) {
	}
	write(`select 2`)
	if s := clock.firstWrite(part); !s.Equal(first) {
		t.Errorf("a second write before any answer moved S by %v; want S at the turn's first write", s.Sub(first))
	}
	answer()
	began, ended = write(`select 3`)
	if s := clock.firstWrite(part); s.Before(began) || s.After(ended) {
		t.Errorf("S is %v after the start of the first write after an answer, which took %v; want it inside that write", s.Sub(began), ended.Sub(began))
	}
}

// A batch must use its own write even after a preceding operation has left an older send time
// on the connection. Exec mode writes through pgconn.ExecBatch rather than Frontend.Flush; the
// other modes use the frontend. The clock must work with and without the registry's tracer.
func TestABatchStartsItsClockAfterThePrecedingOperation(t *testing.T) {
	// Not parallel: each row installs the process's lock timers.
	pool := testPool(t, false)
	for _, mode := range []struct {
		name string
		mode pgx.QueryExecMode
	}{
		{"exec", pgx.QueryExecModeExec},
		{"cache statement", pgx.QueryExecModeCacheStatement},
		{"cache describe", pgx.QueryExecModeCacheDescribe},
		{"describe exec", pgx.QueryExecModeDescribeExec},
		{"simple protocol", pgx.QueryExecModeSimpleProtocol},
	} {
		t.Run(mode.name, func(t *testing.T) {
			for _, traced := range []bool{true, false} {
				name := "traced"
				if !traced {
					name = "untraced"
				}
				t.Run(name, func(t *testing.T) {
					r := instrumented(t, pool)
					config := pool.Config().ConnConfig.Copy()
					config.DefaultQueryExecMode = mode.mode
					if !traced {
						config.Tracer = nil
					}
					conn, err := pgx.ConnectConfig(r.ctx, config)
					must(t, err)
					t.Cleanup(func() { _ = conn.Close(context.Background()) })
					for send := 1; send <= 2; send++ {
						r.sql(conn, `select pg_sleep(0.02)`)

						var batch pgx.Batch
						batch.Queue(`begin`)
						var locks Batch
						locks.Queue(&batch, LockIssueRank("FRESH-PART"))
						batch.Queue(`select pg_sleep(0.02)`)
						batch.Queue(`commit`)
						began := time.Now()
						results := locks.Send(r.ctx, conn, &batch)
						sent := time.Now()
						part := results.(*partResults).part
						must(t, results.Close())
						if part.at.IsZero() {
							t.Fatal("the batch has no write-clock reading")
						}
						if part.at.Before(began) || part.at.After(sent) {
							t.Errorf("S is %v after this part's send began, which took %v; want its own write, not the preceding operation's", part.at.Sub(began), sent.Sub(began))
						}
						holds := 0
						if traced {
							holds = send
						}
						r.counts(&IssueRank, send, holds)
					}
				})
			}
		})
	}
}

// A part that pgconn.ExecBatch writes beneath Go's TLS client starts at the first record that can
// carry its T0, never at a control record the client writes on its own (transport.carries). In the
// TLS 1.3 row the server asks for a KeyUpdate, which the client's Read answers before the part's
// data; each row then writes a part's opening messages, then arms a fresh part and closes its
// write side, whose alert is that part's only write: the fresh part has no S and logs its missing
// clock (sentPart.readS). The records' sizes are those tls13ControlRecordMax and the legacy type
// rule rest on, written by the running Go. Not parallel: it replaces the default logger.
func TestADirectPartTakesNoGoTLSControlRecord(t *testing.T) {
	for _, row := range []struct {
		name    string
		version uint16
		suites  []uint16
		alert   int // the size of the client's close_notify record
	}{
		{"TLS 1.3", tls.VersionTLS13, nil, 24},
		{"TLS 1.2 CBC-SHA256", tls.VersionTLS12, []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA256}, 69},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := &logtest.Recorder{}
			logtest.SetDefault(t, logged)
			peer := dialTLSPeer(t, row.version, row.suites)
			clock := newWriteClock(nil, nil)
			clock.transport.Store(uint32(tlsTransport(row.version)))
			peer.carrier.clock = clock
			part := clock.arm()

			if row.version == tls.VersionTLS13 {
				ack := peer.keyUpdate(t)
				t.Logf("KeyUpdate answer %d bytes of outer type %d", len(ack), ack[0])
				if len(ack) != tls13ControlRecordMax || ack[0] != recordTypeApplicationData {
					t.Errorf("the client answered the KeyUpdate request with a %d-byte record of outer type %d, want %d bytes of type %d", len(ack), ack[0], tls13ControlRecordMax, recordTypeApplicationData)
				}
				if !clock.firstWrite(part).IsZero() {
					t.Error("the client's KeyUpdate answer started the part; want only a record that can carry T0 to start it")
				}
			}
			began := time.Now()
			_, err := peer.client.Write(openingMessages(t))
			must(t, err)
			ended := time.Now()
			opening := testwait.Receive(t, "the client's opening record", peer.records)
			if opening[0] != recordTypeApplicationData || len(opening) <= tls13ControlRecordMax {
				t.Errorf("the opening messages went out in a %d-byte record of outer type %d, want more than %d bytes of type %d", len(opening), opening[0], tls13ControlRecordMax, recordTypeApplicationData)
			}
			first := clock.firstWrite(part)
			if first.Before(began) || first.After(ended) {
				t.Errorf("S is %v after the start of the opening write, which took %v; want it inside that write", first.Sub(began), ended.Sub(began))
			}
			// The tail starts on a later reading of the clock than S, so S would move if it set it.
			for !time.Now().After(first) {
			}
			_, err = peer.client.Write(openingMessages(t))
			must(t, err)
			testwait.Receive(t, "the client's later record", peer.records)
			if s := clock.firstWrite(part); !s.Equal(first) {
				t.Errorf("a later record moved S by %v", s.Sub(first))
			}

			fresh := &sentPart{arm: clockArm{clock: clock, id: clock.arm()}, attempts: []*attempt{newAttempt(LockIssueRank("TLS-CONTROL"))}}
			must(t, peer.client.CloseWrite())
			alert := testwait.Receive(t, "the client's close_notify alert", peer.records)
			wantType := byte(21) // alert
			if row.version == tls.VersionTLS13 {
				wantType = recordTypeApplicationData
			}
			if len(alert) != row.alert || alert[0] != wantType {
				t.Errorf("the client's close_notify went out in a %d-byte record of outer type %d, want %d bytes of type %d", len(alert), alert[0], row.alert, wantType)
			}
			state := peer.client.ConnectionState()
			t.Logf("%s %s: opening record %d bytes, close_notify record %d bytes", tls.VersionName(state.Version), tls.CipherSuiteName(state.CipherSuite), len(opening), len(alert))
			fresh.readS(peer.client)
			failures := slices.DeleteFunc(logged.Records(), func(record slog.Record) bool { return record.Level != slog.LevelError })
			if !fresh.at.IsZero() || len(failures) != 1 || !strings.Contains(failures[0].Message, "no write clock") {
				t.Errorf("a part whose only write was the client's alert read S %v and logged %d errors (%v); want no S and one error that names the missing write clock", fresh.at, len(failures), failures)
			}
		})
	}
}

// tlsPeer is a Go TLS client connected over loopback to a Go TLS server made for one test. Each
// transport write of the client after its handshake, one record, arrives on records; the carrier
// beneath the client's TLS is a clockConn, as installWriteClock's dial makes one.
type tlsPeer struct {
	client  *tls.Conn
	carrier *clockConn
	records chan []byte
	server  net.Conn // the server's TCP connection, beneath its TLS
	keys    []byte   // the server's TLS key log (tls.Config.KeyLogWriter)
}

// dialTLSPeer connects a Go TLS client to a Go TLS server of version and, where suites names any,
// those suites. The server sends no session ticket, so its first record after its handshake is
// the first that a test writes beneath it (tlsPeer.keyUpdate), and it reads the client to its end.
func dialTLSPeer(t *testing.T, version uint16, suites []uint16) *tlsPeer {
	t.Helper()
	certificate, roots := selfSignedCertificate(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	var keys bytes.Buffer
	served := make(chan net.Conn, 1)
	go func() {
		defer close(served)
		raw, err := listener.Accept()
		if err != nil {
			return
		}
		defer raw.Close()
		server := tls.Server(raw, &tls.Config{
			Certificates: []tls.Certificate{certificate}, MinVersion: version, MaxVersion: version,
			CipherSuites: suites, SessionTicketsDisabled: true, KeyLogWriter: &keys,
		})
		if server.Handshake() != nil {
			return
		}
		served <- raw
		_, _ = io.Copy(io.Discard, server)
	}()
	tcp, err := net.Dial("tcp", listener.Addr().String())
	must(t, err)
	t.Cleanup(func() { _ = tcp.Close() })
	recorder := &recordingConn{Conn: tcp}
	peer := &tlsPeer{carrier: &clockConn{Conn: recorder}, records: make(chan []byte, 16)}
	peer.client = tls.Client(peer.carrier, &tls.Config{
		RootCAs: roots, ServerName: "advisorystore.test", MinVersion: version, MaxVersion: version, CipherSuites: suites,
	})
	must(t, peer.client.Handshake())
	if peer.server = testwait.Receive(t, "the TLS server's handshake", served); peer.server == nil {
		t.Fatal("the TLS server's handshake failed")
	}
	peer.keys = keys.Bytes()
	recorder.records = peer.records
	return peer
}

// keyUpdate has the server ask the client for a KeyUpdate, lets the client's Read answer it, and
// answers the client's answer, the record its Read wrote. The request is the server's first
// record after its handshake, sealed beneath the server's TLS with its first application traffic
// secret, from its key log (RFC 8446 sections 4.6.3, 5.2, 5.3 and 7.1).
func (p *tlsPeer) keyUpdate(t *testing.T) []byte {
	t.Helper()
	var secret []byte
	for line := range strings.SplitSeq(string(p.keys), "\n") {
		if fields := strings.Fields(line); len(fields) == 3 && fields[0] == "SERVER_TRAFFIC_SECRET_0" {
			var err error
			secret, err = hex.DecodeString(fields[2])
			must(t, err)
		}
	}
	if secret == nil {
		t.Fatal("the TLS server logged no application traffic secret")
	}
	var newHash func() hash.Hash
	var newAEAD func(key []byte) (cipher.AEAD, error)
	var keySize int
	switch suite := p.client.ConnectionState().CipherSuite; suite {
	case tls.TLS_AES_128_GCM_SHA256:
		newHash, newAEAD, keySize = sha256.New, newGCM, 16
	case tls.TLS_AES_256_GCM_SHA384:
		newHash, newAEAD, keySize = sha512.New384, newGCM, 32
	case tls.TLS_CHACHA20_POLY1305_SHA256:
		newHash, newAEAD, keySize = sha256.New, chacha20poly1305.New, chacha20poly1305.KeySize
	default:
		t.Fatalf("the connection negotiated %s, which no TLS 1.3 KeyUpdate request here can seal", tls.CipherSuiteName(suite))
	}
	aead, err := newAEAD(expandLabel(t, newHash, secret, "key", keySize))
	must(t, err)
	// The record's sequence number is 0, so its nonce is the write IV itself.
	nonce := expandLabel(t, newHash, secret, "iv", aead.NonceSize())
	request := []byte{24, 0, 0, 1, 1, 22} // key_update, 1 byte: update_requested; inner type handshake
	header := []byte{recordTypeApplicationData, 3, 3, 0, byte(len(request) + aead.Overhead())}
	_, err = p.server.Write(aead.Seal(bytes.Clone(header), nonce, request, header))
	must(t, err)
	read := make(chan error, 1)
	go func() {
		_, err := p.client.Read(make([]byte, 1))
		read <- err
	}()
	answer := testwait.Receive(t, "the client's answer to the KeyUpdate request", p.records)
	must(t, p.client.SetReadDeadline(time.Now()))
	var timeout net.Error
	if err := testwait.Receive(t, "the client's read to end", read); !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("the client's read ended with %v, want its deadline", err)
	}
	return answer
}

// expandLabel is TLS 1.3's HKDF-Expand-Label with an empty context (RFC 8446 section 7.1).
func expandLabel(t *testing.T, newHash func() hash.Hash, secret []byte, label string, length int) []byte {
	t.Helper()
	label = "tls13 " + label
	info := append([]byte{byte(length >> 8), byte(length), byte(len(label))}, label...)
	key, err := hkdf.Expand(newHash, secret, string(append(info, 0)), length)
	must(t, err)
	return key
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// selfSignedCertificate is a certificate for advisorystore.test made for one test, and a pool
// that trusts it.
func selfSignedCertificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{"advisorystore.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	must(t, err)
	leaf, err := x509.ParseCertificate(der)
	must(t, err)
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, roots
}

// recordingConn sends a copy of each write to records, once records is set.
type recordingConn struct {
	net.Conn
	records chan<- []byte
}

func (c *recordingConn) Write(b []byte) (int, error) {
	if c.records != nil {
		c.records <- bytes.Clone(b)
	}
	return c.Conn.Write(b)
}

// openingMessages are the messages pgconn.ExecBatch writes for a part's opening T0 in
// QueryExecModeExec: the unnamed Parse, Bind, Describe and Execute of clockSQL, whose rewriter
// pgx strips (clockArm.RewriteQuery), and here the Sync that ends a batch.
func openingMessages(t *testing.T) []byte {
	t.Helper()
	var b []byte
	for _, message := range []pgproto3.FrontendMessage{
		&pgproto3.Parse{Query: clockSQL}, &pgproto3.Bind{}, &pgproto3.Describe{ObjectType: 'P'}, &pgproto3.Execute{}, &pgproto3.Sync{},
	} {
		var err error
		b, err = message.Encode(b)
		must(t, err)
	}
	return b
}
