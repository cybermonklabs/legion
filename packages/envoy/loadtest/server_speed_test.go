package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestServerSpeedTimesItsComputationOnTheServer(t *testing.T) {
	t.Parallel()
	dsn := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(dsn, []byte(storetest.Open(t).Pool.Config().ConnString()), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := serverSpeedCommand([]string{"-dsn-file", dsn, "-times", "2"}, &out); err != nil {
		t.Fatal(err)
	}
	var got serverSpeed
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Seconds) != 2 || len(got.At) != 2 || got.Seconds[0] < 0.05 || got.Seconds[1] < 0.05 {
		t.Errorf("server-speed printed %s, want two runs of a computation that takes the server some time", out.String())
	}
}
