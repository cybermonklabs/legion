package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func serverNetworkTestDSN(t *testing.T, dsn string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(file, []byte(dsn), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestServerNetworkCountsTheBytesThatArrive(t *testing.T) {
	t.Parallel()
	dsn := serverNetworkTestDSN(t, storetest.Open(t).Pool.Config().ConnString())
	var out bytes.Buffer
	started := time.Now()
	if err := serverNetworkCommand([]string{"-dsn-file", dsn, "-conns", "2", "-warmup", "100ms", "-duration", "400ms"}, &out); err != nil {
		t.Fatal(err)
	}
	var got networkLimit
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Conns != 2 || got.Seconds < 0.4 || got.At.Sub(started) < 100*time.Millisecond {
		t.Errorf("server-network printed %s, want 2 connections counted over at least 0.4 s after the warm-up", out.String())
	}
	if got.BytesPerS < 2e6 {
		t.Errorf("server-network counted %g bytes a second, want at least the 100 kB rows that two connections take", got.BytesPerS)
	}
}

func TestServerNetworkSaysWhyNoRowArrived(t *testing.T) {
	t.Parallel()
	dsn := storetest.Open(t).Pool.Config().ConnString()
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	var out bytes.Buffer
	// PostgreSQL can lose a 1 ms timeout marker while it starts a statement and call it a user cancel.
	err := serverNetworkCommand([]string{"-dsn-file", serverNetworkTestDSN(t, dsn+sep+"statement_timeout=100ms"), "-conns", "1", "-warmup", "1m"}, &out)
	if err == nil || !strings.Contains(err.Error(), "statement timeout") || out.Len() > 0 {
		t.Errorf("a server that ends every read gives the error %v and prints %q, want its reason and no limit", err, out.String())
	}
}
