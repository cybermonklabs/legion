package testnats

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"

	"github.com/sjawhar/envoy/testcheckout"
)

const (
	envoyGoMod       = "packages/envoy/go.mod"
	stampValueFile   = "bazel/go/nats_server_stamp.bzl"
	natsServerModule = "github.com/nats-io/nats-server/v2"
)

type linkedRelease struct {
	version, commit string
	replaced        bool
}

func releaseCommitOf(stampFile, release string) (string, error) {
	row := regexp.MustCompile(`"` + regexp.QuoteMeta(release) + `": "([0-9a-f]{40})"`).FindStringSubmatch(stampFile)
	if row == nil {
		return "", fmt.Errorf("NATS_SERVER_RELEASE_COMMITS of %s holds no commit of nats-server %s", stampValueFile, release)
	}
	return row[1], nil
}

func linkedReleaseOf(name, gomod, stampFile string) (linkedRelease, error) {
	file, err := modfile.Parse(name, []byte(gomod), nil)
	if err != nil {
		return linkedRelease{}, err
	}
	var requires []string
	for _, require := range file.Require {
		if require.Mod.Path == natsServerModule {
			requires = append(requires, require.Mod.Version)
		}
	}
	var replaces []*modfile.Replace
	for _, replace := range file.Replace {
		if replace.Old.Path == natsServerModule {
			replaces = append(replaces, replace)
		}
	}
	if len(requires) != 1 || len(replaces) > 1 {
		return linkedRelease{}, fmt.Errorf("%s holds %d requires of nats-server and %d replaces of it; want one require and at most one replace", name, len(requires), len(replaces))
	}
	release := linkedRelease{version: strings.TrimPrefix(requires[0], "v"), replaced: len(replaces) == 1}
	if !release.replaced {
		if release.commit, err = releaseCommitOf(stampFile, requires[0]); err != nil {
			return linkedRelease{}, fmt.Errorf("%s requires nats-server %s with no replace: %w", name, requires[0], err)
		}
		return release, nil
	}
	if old := replaces[0].Old.Version; old != "" {
		return linkedRelease{}, fmt.Errorf("%s replaces nats-server %s alone; want a replace of every version", name, old)
	}
	if release.commit, err = module.PseudoVersionRev(replaces[0].New.Version); err != nil {
		return linkedRelease{}, fmt.Errorf("%s replaces nats-server with %s, which names no commit: %w", name, replaces[0].New, err)
	}
	return release, nil
}

func repositoryFile(t testing.TB, path string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), filepath.FromSlash(path)))
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(text)
}

func serverAnnounces(t testing.TB, rawURL string) (version, commit string) {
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

// UnstampedRefusal is the message of test, in the package at directory below the repository's root,
// for a server that announces no git_commit. Its command runs that test with the stamp.
func UnstampedRefusal(server, version, directory, test string) string {
	return fmt.Sprintf("%s announces version %s and no git_commit, so the stamp rule did not build it. At the repository's root, run: "+
		"go test $(packages/envoy/scripts/nats-server-stamp.sh) -tags testhooks -count=1 -run '^%s$' ./%s", server, version, test, directory)
}
