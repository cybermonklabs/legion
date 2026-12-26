//go:build natslive

package testnats_test

import (
	"io"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
)

// testdata/nats-server-2.15.4-info.txt is the first line the stock nats-server 2.15.4 release
// binary sent on a plain TCP connection to its client port: the release of .github/ci-tools.yaml's
// nats-server row, which realhub's nats_server target selects on linux_amd64. A release build
// announces upstream's git_commit, which a test binary's unstamped in-process server leaves out.
// These commands, run from the repository root, captured it:
//
//	dir=$(mktemp -d)
//	curl -fsSL -o "$dir/release.tar.gz" https://github.com/nats-io/nats-server/releases/download/v2.15.4/nats-server-v2.15.4-linux-amd64.tar.gz
//	echo "f18e89a0646174fef4eae3ba9f6e8bec96f277657f089f1c2e6b51d3f37b9d85  $dir/release.tar.gz" | sha256sum -c -
//	tar -xzf "$dir/release.tar.gz" -C "$dir"
//	"$dir/nats-server-v2.15.4-linux-amd64/nats-server" -a 127.0.0.1 -p 47247 2>/dev/null & sleep 1
//	head -n 1 </dev/tcp/127.0.0.1/47247 >packages/envoy/internal/testnats/testdata/nats-server-2.15.4-info.txt
//	kill $!
//
// The listener sends that line and then, as the server does while it waits for a CONNECT, keeps
// the connection open until the reader closes it.
func TestReadServerInfoReadsTheVersionAndGitCommitOfTheFirstInfoLine(t *testing.T) {
	t.Parallel()
	info, err := os.ReadFile("testdata/nats-server-2.15.4-info.txt")
	if err != nil {
		t.Fatal(err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		if _, err := conn.Write(info); err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, conn)
	}()
	version, gitCommit := testnats.ReadServerInfo(t, "nats://"+listener.Addr().String())
	if version != "2.15.4" || gitCommit != "0045630" {
		t.Fatalf("ReadServerInfo read version %q and git_commit %q, want 2.15.4 and 0045630", version, gitCommit)
	}
}
