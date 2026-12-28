package testnats_test

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOnlyAConfigurationThatNamesALoginLimitHasOne(t *testing.T) {
	t.Parallel()
	if limit := loginLimit(t, ""); limit <= testwait.UntilGiveUp(t) {
		t.Fatalf("the server ends a login after %s, before the client gives up on it", limit)
	}
	if limit := loginLimit(t, "timeout: 2"); limit != 2*time.Second {
		t.Fatalf("the server ends a login after %s, want the 2 s that its configuration names", limit)
	}
}

func loginLimit(t *testing.T, named string) time.Duration {
	t.Helper()
	_, public := testnats.User(t)
	server, _ := testnats.StartConfig(t, "authorization {\n  "+named+"\n  users = [ { nkey: "+public+" } ]\n}\n", nil, false)
	request, err := http.NewRequestWithContext(testnats.Context(t), http.MethodGet, server.MonitorURL()+"/varz", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("read the server's settings: %v", err)
	}
	defer response.Body.Close()
	var settings struct {
		Seconds float64 `json:"auth_timeout"`
	}
	if err := json.NewDecoder(response.Body).Decode(&settings); err != nil {
		t.Fatalf("decode the server's settings: %v", err)
	}
	return time.Duration(settings.Seconds * float64(time.Second))
}

type withheldLogin struct{ net.Conn }

func (c withheldLogin) Write(login []byte) (int, error) { return len(login), nil }

type withheldFirstLogin struct{ dials atomic.Int32 }

func (d *withheldFirstLogin) Dial(network, address string) (net.Conn, error) {
	conn, err := net.Dial(network, address)
	if err == nil && d.dials.Add(1) == 1 {
		return withheldLogin{conn}, nil
	}
	return conn, err
}

func TestAwaitConnectSeedTriesAgainOnceTheServersLoginLimitEndedATry(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	_, url := testnats.StartConfig(t, "authorization {\n  timeout: 0.5\n  users = [ { nkey: "+public+" } ]\n}\n", nil, false)
	dialer := &withheldFirstLogin{}
	conn, err := testnats.AwaitConnectSeed(t, url, seed, natsgo.SetCustomDialer(dialer))
	if err != nil {
		t.Fatalf("connect after %d tries: %v", dialer.dials.Load(), err)
	}
	conn.Close()
	other, _ := testnats.User(t)
	refused := &withheldFirstLogin{}
	refused.dials.Store(1)
	if _, err := testnats.AwaitConnectSeed(t, url, other, natsgo.SetCustomDialer(refused)); !errors.Is(err, natsgo.ErrAuthorization) {
		t.Fatalf("a user the server does not know = %v after %d tries, want its refusal", err, refused.dials.Load()-1)
	}
}
