package testnats

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
)

const envoyGoMod = "../../go.mod"

var (
	natsServerRequire = regexp.MustCompile(`(?m)^\s*(?:require\s+)?github\.com/nats-io/nats-server/v2\s+v(\S+)\s*$`)
	natsServerReplace = regexp.MustCompile(`(?m)^replace\s+github\.com/nats-io/nats-server/v2\s+=>\s+\S+\s+v\S+-([0-9a-f]{12})\s*$`)
)

func replacedReleaseOf(gomod []byte) (version, commit string, err error) {
	requires := natsServerRequire.FindAllSubmatch(gomod, -1)
	replaces := natsServerReplace.FindAllSubmatch(gomod, -1)
	if len(requires) != 1 || len(replaces) != 1 {
		return "", "", fmt.Errorf("%s holds %d requires of nats-server and %d replaces of it by a pseudo-version; want one of each", envoyGoMod, len(requires), len(replaces))
	}
	return string(requires[0][1]), string(replaces[0][1]), nil
}

func replacedRelease(t *testing.T) (version, commit string) {
	t.Helper()
	data, err := os.ReadFile(envoyGoMod)
	if err != nil {
		t.Fatalf("read Envoy's go.mod: %v", err)
	}
	version, commit, err = replacedReleaseOf(data)
	if err != nil {
		t.Fatal(err)
	}
	return version, commit
}

func serverAnnounces(t *testing.T, rawURL string) (version, commit string) {
	t.Helper()
	server, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse the server's URL %s: %v", rawURL, err)
	}
	ctx := Context(t)
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", server.Host)
	if err != nil {
		t.Fatalf("dial %s: %v", server.Host, err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetReadDeadline(deadline); err != nil {
			t.Fatalf("bound the read of %s's INFO: %v", server.Host, err)
		}
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("read %s's INFO: %v", server.Host, err)
	}
	payload, ok := strings.CutPrefix(strings.TrimSpace(line), "INFO ")
	if !ok {
		t.Fatalf("%s's first line is %q, not its INFO", server.Host, line)
	}
	var info struct {
		Version   string `json:"version"`
		GitCommit string `json:"git_commit"`
	}
	if err := json.Unmarshal([]byte(payload), &info); err != nil {
		t.Fatalf("parse %s's INFO %q: %v", server.Host, payload, err)
	}
	return info.Version, info.GitCommit
}
