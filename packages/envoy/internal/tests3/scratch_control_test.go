package tests3

import (
	"bufio"
	"encoding/binary"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

// A negative control of INFRA-8065, on a scratch commit that never merges: each test reaches a
// server the grade Job started on its own host, at the address --test_env names. Under
// linux-sandbox with block-network neither address answers; with --strategy=TestRunner=local both do.

func TestScratchControlDialsTheHostNATS(t *testing.T) {
	addr := os.Getenv("SCRATCH_NATS_ADDR")
	if addr == "" {
		t.Fatal("SCRATCH_NATS_ADDR is unset")
	}
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatalf("dial the host's nats-server at %s: %v", addr, err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "INFO ") {
		t.Fatalf("read the host nats-server's INFO line at %s: %q, %v", addr, line, err)
	}
	t.Logf("the host's nats-server at %s answered %.40s", addr, line)
}

func TestScratchControlConnectsToTheHostPostgres(t *testing.T) {
	addr := os.Getenv("SCRATCH_PG_ADDR")
	if addr == "" {
		t.Fatal("SCRATCH_PG_ADDR is unset")
	}
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatalf("dial the host's Postgres at %s: %v", addr, err)
	}
	defer conn.Close()
	// SSLRequest: length 8, code 80877103; a Postgres server answers one byte, N or S.
	request := make([]byte, 8)
	binary.BigEndian.PutUint32(request[0:4], 8)
	binary.BigEndian.PutUint32(request[4:8], 80877103)
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write(request); err != nil {
		t.Fatalf("send an SSLRequest to the host's Postgres at %s: %v", addr, err)
	}
	answer := make([]byte, 1)
	if _, err := conn.Read(answer); err != nil || (answer[0] != 'N' && answer[0] != 'S') {
		t.Fatalf("read the host Postgres's answer at %s: %q, %v", addr, answer, err)
	}
	t.Logf("the host's Postgres at %s answered %q to an SSLRequest", addr, answer)
}
