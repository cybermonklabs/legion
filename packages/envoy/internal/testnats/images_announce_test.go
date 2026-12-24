//go:build natslive

package testnats

import (
	"bufio"
	"encoding/json"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
)

const (
	envoyGoMod     = "../../go.mod"
	hubImageLoaded = "LEGION_TEST_NATS_HUB_IMAGE"
)

var (
	natsServerRequire = regexp.MustCompile(`(?m)^\s*(?:require\s+)?github\.com/nats-io/nats-server/v2\s+v(\S+)\s*$`)
	natsServerReplace = regexp.MustCompile(`(?m)^replace\s+github\.com/nats-io/nats-server/v2\s+=>\s+\S+\s+v\S+-([0-9a-f]{12})\s*$`)
)

func TestTheHubImageAnnouncesTheReplacedRelease(t *testing.T) {
	version, commit := replacedRelease(t)
	announcedVersion, announcedCommit := serverAnnounces(t, startImage(t, hubImage(t), "port: 4222\n", nil))
	if announcedVersion != version || announcedCommit != commit[:7] {
		t.Errorf("%s's server announces version %q and git_commit %q in its INFO; %s requires nats-server v%s and replaces it with the fork at %s",
			HubImage, announcedVersion, announcedCommit, envoyGoMod, version, commit)
	}
}

func replacedRelease(t *testing.T) (version, commit string) {
	t.Helper()
	data, err := os.ReadFile(envoyGoMod)
	if err != nil {
		t.Fatalf("read Envoy's go.mod: %v", err)
	}
	requires := natsServerRequire.FindAllSubmatch(data, -1)
	replaces := natsServerReplace.FindAllSubmatch(data, -1)
	if len(requires) != 1 || len(replaces) != 1 {
		t.Fatalf("%s holds %d requires of nats-server and %d replaces of it by a pseudo-version; want one of each", envoyGoMod, len(requires), len(replaces))
	}
	return string(requires[0][1]), string(replaces[0][1])
}

func hubImage(t *testing.T) string {
	t.Helper()
	loaded := os.Getenv(hubImageLoaded)
	if loaded == "" {
		return HubImage
	}
	_, digest, ok := strings.Cut(HubImage, "@sha256:")
	if !ok || len(digest) < 8 {
		t.Fatalf("HubImage is %s, which names no sha256 digest", HubImage)
	}
	if !strings.Contains(loaded, digest[:8]) {
		t.Fatalf("%s names %s, the image this target loads, and its tag lacks %s, the start of HubImage's digest: load the pull of that digest", hubImageLoaded, loaded, digest[:8])
	}
	return loaded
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
