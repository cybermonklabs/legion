//go:build privacyharness

package testprivacy

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestFailedStartClosesTheCallersHeldSocket(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if _, err = Start(Config{}, Listeners{API: listener}); err == nil {
		t.Fatal("invalid configuration started")
	}
	if _, err = listener.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatal("failed start did not close its held socket")
	}
}

func TestPeerRestartKeepsExistingClientTrustAndPrivateCredentials(t *testing.T) {
	p, c := fixturePeer(t)
	client := p.Client()
	defer client.CloseIdleConnections()
	token := tokenFor(t, p, "1")
	request(t, client, "GET", "https://api.github.com/repos/acme/widgets", token, "", 200)
	ca, err := os.ReadFile(p.Ready().CAFile)
	if err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(t.TempDir(), "fixture.crt")
	if err = p.InstallCA(installed); err != nil {
		t.Fatal(err)
	}
	client.CloseIdleConnections()
	p.Close()
	p, err = Start(c, Listeners{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	after, err := os.ReadFile(p.Ready().CAFile)
	if err != nil || !bytes.Equal(ca, after) {
		t.Fatal("restart changed the run CA")
	}
	if err = p.InstallCA(installed); err != nil {
		t.Fatal("restart could not keep the installed run CA")
	}
	proxy, err := url.Parse(p.Ready().ProxyURL)
	if err != nil {
		t.Fatal(err)
	}
	// Keep the original client's loaded RootCAs; only its held peer address moves.
	client.Transport.(*http.Transport).Proxy = http.ProxyURL(proxy)
	request(t, client, "GET", "https://api.github.com/repos/acme/widgets", token, "", 200)
	if err = p.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestUnsetObservationTimesAreAbsentFromTheWire(t *testing.T) {
	for _, value := range []any{Event{Kind: "request"}, heldReceivePack{Nonce: "fresh"}} {
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(body, []byte("0001-01-01")) {
			t.Fatal("unobserved timestamp was serialized as an observation")
		}
		for _, name := range []string{`"at"`, `"barrier_released_at"`, `"received_at"`, `"released_at"`, `"disconnected_at"`, `"completed_at"`, `"expires_at"`, `"credential_expires_at"`} {
			if bytes.Contains(body, []byte(name)) {
				t.Fatalf("zero observation emitted %s", name)
			}
		}
	}
}

func TestRecordingPeerReplaysCapturedRepositoryReadCases(t *testing.T) {
	p, _ := fixturePeer(t)
	client := p.Client()
	defer client.CloseIdleConnections()
	control := controlClient(t)
	token := tokenFor(t, p, "1")
	request(t, control, "POST", p.Ready().ControlURL+"/repositories", "", `{"repository":"acme/widgets","capture":"old-name-301"}`, 200)
	moved := request(t, client, "GET", "https://api.github.com/repos/acme/widgets", token, "", 200)
	if moved["full_name"] == "acme/widgets" || moved["id"] != float64(1146927990) {
		t.Fatal("captured redirect did not retain its real target identity")
	}
	request(t, control, "POST", p.Ready().ControlURL+"/repositories", "", `{"repository":"acme/widgets","capture":"missing-404"}`, 200)
	request(t, client, "GET", "https://api.github.com/repos/acme/widgets", token, "", 404)
	request(t, control, "POST", p.Ready().ControlURL+"/repositories", "", `{"repository":"acme/widgets","capture":""}`, 200)
	own := request(t, client, "GET", "https://api.github.com/repos/acme/widgets", token, "", 200)
	if own["id"] != float64(303) || own["full_name"] != "acme/widgets" {
		t.Fatal("own-name capture override did not reset")
	}
	if err := p.Err(); err != nil {
		t.Fatal(err)
	}
}
