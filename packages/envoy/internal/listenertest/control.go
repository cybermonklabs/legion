package listenertest

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// Control is a client of the control server of a listener started with Options.Observe.
type Control struct {
	base   string
	client *http.Client
}

func newControl(t testing.TB, addr string) *Control {
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return &Control{base: "http://" + addr, client: &http.Client{Transport: transport}}
}

// SetNamedClock moves the listener's controlled clock called name forward to at.
func (c *Control) SetNamedClock(t testing.TB, name string, at time.Time) {
	t.Helper()
	move, err := json.Marshal(map[string]any{"name": name, "set": at})
	if err != nil {
		t.Fatalf("listenertest: encode the move of the clock %s to %s: %v", name, at, err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, c.base+"/test/clock", bytes.NewReader(move))
	if err != nil {
		t.Fatalf("listenertest: build the move of the clock %s: %v", name, err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := c.client.Do(request)
	if err != nil {
		t.Fatalf("listenertest: move the clock %s: %v", name, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("listenertest: read the answer to the move of the clock %s: %v", name, err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("listenertest: the move of the clock %s answered %d, want 200: %s", name, response.StatusCode, answer)
	}
}
