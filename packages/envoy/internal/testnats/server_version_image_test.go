//go:build natslive

package testnats

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/testwait"
)

// HubImage's server announces exactly the version and the git_commit its row of
// .github/ci-images.yaml records. The row stands for the image wherever a test reads which server
// the clustered hub runs (TestTheTestsRunTheClusteredHubsServerVersion), so a row the image does not
// match would hold those tests to a server nothing runs. The announcement read is the INFO the
// server sends each client before its CONNECT, which carries the same version and git_commit as its
// /varz and is what a client of the hub reads. A copied row records no git_commit, its server
// announcing upstream's own, so for such a row the version alone is compared.
func TestHubImagesServerAnnouncesItsRowsVersionAndCommit(t *testing.T) {
	row := hubServer(t)
	_, public := User(t)
	config := fmt.Sprintf("authorization {\n  users: [ { nkey: %q } ]\n}\n", public)
	_, uri := StartImageConfig(t, HubImage, config, nil, false)
	if err := announcesRow(serverInfo(t, uri), row); err != nil {
		t.Fatalf("HubImage %s: %v", HubImage, err)
	}
}

// announcesRow says how a server's INFO differs from what row records, or nil where the server
// announces the row's version and, where the row records one, its git_commit.
func announcesRow(info natsserver.Info, row hubRow) error {
	if info.Version == row.Version && (row.GitCommit == "" || info.GitCommit == row.GitCommit) {
		return nil
	}
	return fmt.Errorf("its server announces version %q and git_commit %q, and its %s row (%s) records version %q and git_commit %q",
		info.Version, info.GitCommit, repoPath(ciImagesFile), row.Row, row.Version, row.GitCommit)
}

// serverInfo reads the INFO line the server at uri sends a client that has just connected.
func serverInfo(t *testing.T, uri string) natsserver.Info {
	t.Helper()
	server, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse the server's URL %s: %v", uri, err)
	}
	end, bounded := testwait.GiveUpAt(t)
	var dialer net.Dialer
	if bounded {
		dialer.Deadline = end
	}
	conn, err := dialer.Dial("tcp", server.Host)
	if err != nil {
		t.Fatalf("dial the server at %s: %v", server.Host, err)
	}
	defer conn.Close()
	if bounded {
		if err := conn.SetDeadline(end); err != nil {
			t.Fatal(err)
		}
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("read the server's first line: %v", err)
	}
	payload, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), "INFO ")
	if !ok {
		t.Fatalf("the server's first line is %q, want its INFO", line)
	}
	var info natsserver.Info
	if err := json.Unmarshal([]byte(payload), &info); err != nil {
		t.Fatalf("decode the server's INFO %s: %v", payload, err)
	}
	return info
}
