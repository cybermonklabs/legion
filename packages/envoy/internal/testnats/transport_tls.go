//go:build unix

package testnats

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
)

// TransportNotTLS is the transport check of the bus's connections: nil exactly when nats.go reads
// conn's transport as not TLS, which conn.TLSConnectionState answers with nats.ErrConnectionNotTLS.
// That reads the socket nats.go actually uses (nats.go v1.55.0 nats.go:2609-2624), after the URL's
// scheme turned on Secure (setupServerPool, :2211-2217), after the server's INFO did
// (checkForSecure, :3062-3084) and after a wss URL's handshake did (ws.go:598-608), which no
// read of the connection's options sees. Any other answer is no such verdict, and comes back as an
// error that says what nats.go answered: a TLS state (the transport is TLS), ErrDisconnected (a
// connection read while down, or after it closed), or any other error.
func TransportNotTLS(conn *natsgo.Conn) error {
	if conn == nil {
		return errors.New("no connection to read: nothing was created")
	}
	state, err := conn.TLSConnectionState()
	switch {
	case errors.Is(err, natsgo.ErrConnectionNotTLS):
		return nil
	case err == nil:
		return fmt.Errorf("the transport is TLS (%s, handshake complete %t), where nats.go would answer %v for plain TCP",
			tls.VersionName(state.Version), state.HandshakeComplete, natsgo.ErrConnectionNotTLS)
	default:
		return fmt.Errorf("no verdict: TLSConnectionState answered %q, want exactly %q", err, natsgo.ErrConnectionNotTLS)
	}
}

// TransportOverTLS is the same read as TransportNotTLS with the other verdict: nil exactly when
// conn's transport is TLS and its handshake completed. A connection that is down, closed or plain
// comes back as an error that says what nats.go answered.
func TransportOverTLS(conn *natsgo.Conn) error {
	if conn == nil {
		return errors.New("no connection to read: nothing was created")
	}
	state, err := conn.TLSConnectionState()
	switch {
	case err != nil:
		return fmt.Errorf("TLSConnectionState answered %q, want a TLS state", err)
	case !state.HandshakeComplete:
		return errors.New("TLSConnectionState answered a TLS state whose handshake did not complete")
	default:
		return nil
	}
}

// TransportTLSListener names the listener of a TransportTLS server that serves TLS.
type TransportTLSListener int

const (
	// TransportTLSClientPort is a server whose client port requires TLS (a top-level tls block), so
	// the INFO it sends every client before any TLS sets tls_required.
	TransportTLSClientPort TransportTLSListener = iota
	// TransportTLSWebsocket is a server whose websocket listener serves TLS (a websocket block with
	// a tls block of its own, nats-server v2.15.1 server/opts.go's websocket parser), and whose
	// client port stays plain.
	TransportTLSWebsocket
)

func (l TransportTLSListener) String() string {
	switch l {
	case TransportTLSClientPort:
		return "the client port"
	case TransportTLSWebsocket:
		return "the websocket listener"
	default:
		return "listener " + strconv.Itoa(int(l))
	}
}

// TransportTLS is a NATS server of a test's own that serves TLS on one listener, with a certificate
// made for that server alone (TransportStartTLS).
type TransportTLS struct {
	// Address is the host and port of the listener that serves TLS: the server's own client port,
	// not the relay's, since the relay holds back a part of a line until its LF reaches it
	// (protocolStream.filter), which would hold a TLS record that carries none; or its websocket
	// port, which no relay serves. The client port's host is an address testport draws from
	// 127.0.0.0/8 for each server (startIn), so a certificate made before the start cannot name
	// it: the certificate names the server transportServerName, and Trust checks that name.
	Address string
	roots   *x509.CertPool
}

// transportServerName is the name the certificate of a TransportTLS server holds, and the name
// Trust has the client check it against, whatever address the client dials.
const transportServerName = "transport.testnats.invalid"

// Trust is the option that has a connection trust the server's certificate, and the system's roots
// not at all, and check it against the name it holds (transportServerName). It sets the
// connection's TLSConfig alone: neither Secure nor any other TLS option, so a nats:// URL gets TLS
// from the server's INFO alone, and a tls:// or wss:// URL from its scheme.
func (s *TransportTLS) Trust() natsgo.Option {
	roots := s.roots
	return func(o *natsgo.Options) error {
		o.TLSConfig = &tls.Config{RootCAs: roots, ServerName: transportServerName, MinVersion: tls.VersionTLS12}
		return nil
	}
}

// TransportStartTLS starts a NATS server of the test's own whose listener serves TLS, with a
// certificate for transportServerName made here and trusted by Trust alone, and returns it once
// the server accepts connections and reports what the listener serves: for
// TransportTLSClientPort, that it requires TLS of every client (its /varz tls_required); for
// TransportTLSWebsocket, the websocket port it listens on. A server that cannot start, or that
// does not report that, fails the test, so a control that has no TLS server to dial fails rather
// than passes.
func TransportStartTLS(t testing.TB, listener TransportTLSListener) *TransportTLS {
	t.Helper()
	certFile, keyFile, roots := transportCertificate(t)
	var config string
	switch listener {
	case TransportTLSClientPort:
		config = fmt.Sprintf("host: 127.0.0.1\ntls {\n  cert_file: %q\n  key_file: %q\n}\n", certFile, keyFile)
	case TransportTLSWebsocket:
		config = fmt.Sprintf("host: 127.0.0.1\nwebsocket {\n  host: 127.0.0.1\n  port: -1\n  tls {\n    cert_file: %q\n    key_file: %q\n  }\n}\n", certFile, keyFile)
	default:
		t.Fatalf("testnats: no TLS server for %s", listener)
	}
	server := startIn(t, "", config, nil, nil)
	srv := server.natsServer()
	if srv == nil {
		t.Fatalf("testnats: the TLS server for %s stopped before it was read", listener)
	}
	varz, err := srv.Varz(&natsserver.VarzOptions{})
	if err != nil {
		t.Fatalf("testnats: read the TLS server's /varz: %v", err)
	}
	s := &TransportTLS{roots: roots}
	switch listener {
	case TransportTLSClientPort:
		if !varz.TLSRequired {
			t.Fatalf("testnats: the server for %s does not require TLS (/varz tls_required false), so its INFO would not ask a nats:// client for it: %s", listener, server.Log())
		}
		addr, ok := srv.Addr().(*net.TCPAddr)
		if !ok {
			t.Fatalf("testnats: the TLS server's client listener is %v, want a TCP address", srv.Addr())
		}
		s.Address = addr.String()
	case TransportTLSWebsocket:
		if varz.Websocket.Port <= 0 || varz.Websocket.NoTLS {
			t.Fatalf("testnats: the server for %s reports websocket port %d, no_tls %t: %s", listener, varz.Websocket.Port, varz.Websocket.NoTLS, server.Log())
		}
		s.Address = net.JoinHostPort(varz.Websocket.Host, strconv.Itoa(varz.Websocket.Port))
	}
	return s
}

// transportCertificate makes a self-signed certificate for transportServerName and its key, writes
// both as PEM files nats-server's tls block reads (cert_file, key_file) into a directory the test
// removes, and returns their paths and a pool holding the certificate alone.
func transportCertificate(t testing.TB) (certFile, keyFile string, roots *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("testnats: make the TLS server's key: %v", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		t.Fatalf("testnats: draw the TLS certificate's serial: %v", err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "testnats transport TLS"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              []string{transportServerName},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("testnats: sign the TLS certificate: %v", err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("testnats: read back the TLS certificate: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("testnats: encode the TLS server's key: %v", err)
	}
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("testnats: write the TLS certificate: %v", err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("testnats: write the TLS server's key: %v", err)
	}
	roots = x509.NewCertPool()
	roots.AddCert(certificate)
	return certFile, keyFile, roots
}
