package testbridge

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/net/http/httpproxy"
)

type fatalRecorder struct {
	testing.TB
	messages []string
}

func (r *fatalRecorder) Helper() {}

func (r *fatalRecorder) Fatalf(format string, args ...any) {
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
	runtime.Goexit()
}

func requireReaperOffWith(t *testing.T, value string, set bool) (messages []string, passed bool) {
	t.Helper()
	t.Setenv(reaperOff, value)
	if !set {
		if err := os.Unsetenv(reaperOff); err != nil {
			t.Fatal(err)
		}
	}
	recorder := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		RequireReaperOff(recorder)
		passed = true
	}()
	<-done
	return recorder.messages, passed
}

func TestRequireReaperOffRefusesWhileTheReaperIsOn(t *testing.T) {
	for _, c := range []struct {
		name, value string
		set         bool
	}{
		{"unset", "", false},
		{"empty", "", true},
		{"false", "false", true},
		{"1, which testcontainers-go reads as on", "1", true},
		{"TRUE, which testcontainers-go reads as on", "TRUE", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			messages, passed := requireReaperOffWith(t, c.value, c.set)
			if passed || len(messages) != 1 || !strings.Contains(messages[0], reaperOff+"=true") {
				t.Errorf("RequireReaperOff with %s %q: went on %t, refusals %q; want one refusal that names %s=true, and nothing after it", reaperOff, c.value, passed, messages, reaperOff)
			}
		})
	}
}

func TestRequireReaperOffPassesTheSettingItsRefusalNames(t *testing.T) {
	messages, passed := requireReaperOffWith(t, "true", true)
	if !passed || len(messages) != 0 {
		t.Errorf("RequireReaperOff with %s=true: went on %t, refusals %q; want it to go on with none", reaperOff, passed, messages)
	}
}

func TestClientSendsNothingToTheEnvironmentsProxy(t *testing.T) {
	answering := func(name string) *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, name) }))
		t.Cleanup(server.Close)
		return server
	}
	proxy, container := answering("the proxy"), answering("the container")
	for name, value := range map[string]string{"HTTP_PROXY": proxy.URL, "http_proxy": proxy.URL, "NO_PROXY": "", "no_proxy": "", "REQUEST_METHOD": ""} {
		t.Setenv(name, value)
	}
	// A connection to 0.0.0.0 reaches this machine, and net/http does not take it for a loopback address.
	address := strings.Replace(container.URL, "127.0.0.1", "0.0.0.0", 1)
	// http.ProxyFromEnvironment reads the environment once in a process, so a second run would ask the first run's proxy.
	throughProxy := withoutProxy()
	throughProxy.Proxy = func(request *http.Request) (*url.URL, error) {
		return httpproxy.FromEnvironment().ProxyFunc()(request.URL)
	}
	for _, c := range []struct {
		name   string
		client *http.Client
		want   string
	}{
		{"control: a client of the environment's proxy", &http.Client{Transport: throughProxy}, "the proxy"},
		{"Client", Client, "the container"},
	} {
		response, err := c.client.Get(address)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || string(got) != c.want {
			t.Errorf("%s was answered by %q (%v), want %s", c.name, got, err, c.want)
		}
	}
}
