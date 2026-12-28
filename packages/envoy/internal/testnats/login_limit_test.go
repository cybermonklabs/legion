package testnats_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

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
