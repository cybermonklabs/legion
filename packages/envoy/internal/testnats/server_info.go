//go:build unix

package testnats

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"net/url"
	"testing"
	"time"
)

// ReadServerInfo reads the version and git_commit that the server at uri announces in the first
// INFO line it sends on a plain TCP connection to its client URL, and closes that connection
// without sending a CONNECT. nats.go keeps no git_commit of the INFO it reads. A server whose build
// stamped no commit, such as a test binary's in-process server, announces none, and gitCommit is
// then "". A dial or a read that fails, or a first line that is not an INFO whose object decodes,
// fails t.
func ReadServerInfo(t testing.TB, uri string) (version, gitCommit string) {
	t.Helper()
	parsed, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("read the server URL %q: %v", uri, err)
	}
	conn, err := net.DialTimeout("tcp", parsed.Host, left(t))
	if err != nil {
		t.Fatalf("dial %s for its INFO: %v", parsed.Host, err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(left(t))); err != nil {
		t.Fatalf("bound the read of %s's INFO: %v", parsed.Host, err)
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatalf("read the first line %s sent: %q, %v", parsed.Host, line, err)
	}
	if operation(line) != "INFO" {
		t.Fatalf("the first line %s sent is not an INFO: %q", parsed.Host, line)
	}
	var info struct {
		Version   string `json:"version"`
		GitCommit string `json:"git_commit"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(bytes.TrimSpace(line)[len("INFO"):]), &info); err != nil {
		t.Fatalf("decode the INFO %s sent: %v: %q", parsed.Host, err, line)
	}
	return info.Version, info.GitCommit
}
