//go:build unix

package testnats

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nkeys"
)

// PublishHeaderBlock publishes on subject, as the nkey user whose seed is seed or, with no seed, as
// the user that uri names, if any, a message whose header block is block byte for byte and whose payload is
// data, on a connection of its own to uri that speaks the client protocol itself, and closes the
// connection once the server has taken the message: its PING after the HPUB is answered. nats.go
// writes a message's header block from its Header map, which holds no empty line inside a block, so a
// test that needs a stored block with bytes past its first empty line sends it this way. A refusal,
// the server's -ERR, fails t.
func PublishHeaderBlock(t testing.TB, uri, seed, subject string, block, data []byte) {
	t.Helper()
	parsed, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("read the server URL %q: %v", uri, err)
	}
	conn, err := net.DialTimeout("tcp", parsed.Host, left(t))
	if err != nil {
		t.Fatalf("dial %s for a raw publish: %v", parsed.Host, err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(left(t))); err != nil {
		t.Fatalf("bound the raw publish's connection: %v", err)
	}
	lines := bufio.NewReader(conn)
	info, err := lines.ReadString('\n')
	if err != nil || !strings.HasPrefix(info, "INFO ") {
		t.Fatalf("read the server's INFO for a raw publish: %q, %v", info, err)
	}
	var greeting struct {
		Nonce string `json:"nonce"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(strings.TrimSpace(info), "INFO ")), &greeting); err != nil {
		t.Fatalf("decode the server's INFO %q: %v", info, err)
	}
	options := map[string]any{
		"verbose": false, "pedantic": false, "protocol": 1, "headers": true, "no_responders": true,
		"name": t.Name() + " raw publish",
	}
	if password, ok := parsed.User.Password(); ok {
		options["user"], options["pass"] = parsed.User.Username(), password
	}
	if seed != "" {
		options["nkey"], options["sig"] = signedNonce(t, seed, greeting.Nonce)
	}
	connect, err := json.Marshal(options)
	if err != nil {
		t.Fatal(err)
	}
	message := fmt.Sprintf("CONNECT %s\r\nHPUB %s %d %d\r\n%s%s\r\nPING\r\n", connect, subject, len(block), len(block)+len(data), block, data)
	if _, err := conn.Write([]byte(message)); err != nil {
		t.Fatalf("send the raw publish on %s: %v", subject, err)
	}
	for {
		line, err := lines.ReadString('\n')
		switch {
		case err != nil:
			t.Fatalf("read the server's answer to the raw publish on %s: %v", subject, err)
		case strings.HasPrefix(line, "PONG"):
			return
		case strings.HasPrefix(line, "-ERR"):
			t.Fatalf("the server refused the raw publish on %s: %s", subject, strings.TrimSpace(line))
		}
	}
}

func signedNonce(t testing.TB, seed, nonce string) (public, signature string) {
	t.Helper()
	user, err := nkeys.FromSeed([]byte(seed))
	if err != nil {
		t.Fatalf("read the seed: %v", err)
	}
	public, err = user.PublicKey()
	if err != nil {
		t.Fatalf("read the seed's public key: %v", err)
	}
	signed, err := user.Sign([]byte(nonce))
	if err != nil {
		t.Fatalf("sign the server's nonce: %v", err)
	}
	return public, base64.RawURLEncoding.EncodeToString(signed)
}
