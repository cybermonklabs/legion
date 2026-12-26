//go:build natslive

package testnats

import (
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"gopkg.in/yaml.v3"
)

// ciImagesFile works from the package directory under go test and in Bazel's runfiles.
const ciImagesFile = "../../../../.github/ci-images.yaml"

var imageVersion = regexp.MustCompile(`^([0-9]+\.[0-9]+\.[0-9]+)(-[a-z0-9.]+)?$`)

// hubServerVersion is HubImage's row of the CI images, the one whose upstream digest is
// HubImage's, and the nats-server version that row's tag names.
func hubServerVersion(t *testing.T) (upstream, version string) {
	t.Helper()
	_, digest, ok := strings.Cut(HubImage, "@")
	if !ok {
		t.Fatalf("HubImage %s names no digest", HubImage)
	}
	data, err := os.ReadFile(ciImagesFile)
	if err != nil {
		t.Fatalf("read the CI images: %v", err)
	}
	var images struct {
		Images []struct {
			Upstream string `yaml:"upstream"`
		} `yaml:"images"`
	}
	if err := yaml.Unmarshal(data, &images); err != nil {
		t.Fatalf("parse %s: %v", repoPath(ciImagesFile), err)
	}
	var rows []string
	for _, image := range images.Images {
		if _, rowDigest, ok := strings.Cut(image.Upstream, "@"); ok && rowDigest == digest {
			rows = append(rows, image.Upstream)
		}
	}
	if len(rows) != 1 {
		t.Fatalf("%s holds %d rows whose upstream digest is HubImage's %s, want exactly one: %q", repoPath(ciImagesFile), len(rows), digest, rows)
	}
	version, err = natsImageVersion(rows[0])
	if err != nil {
		t.Fatalf("the %s row of HubImage: %v", repoPath(ciImagesFile), err)
	}
	return rows[0], version
}

// natsImageVersion is the full nats-server version the tag of upstream, a nats image, names.
func natsImageVersion(upstream string) (string, error) {
	reference, _, _ := strings.Cut(upstream, "@")
	name := reference[strings.LastIndex(reference, "/")+1:]
	repository, tag, ok := strings.Cut(name, ":")
	if repository != "nats" {
		return "", fmt.Errorf("upstream %s is not the nats image", upstream)
	}
	if !ok {
		return "", fmt.Errorf("upstream %s names no tag, so it names no nats-server version", upstream)
	}
	match := imageVersion.FindStringSubmatch(tag)
	if match == nil {
		return "", fmt.Errorf("the tag %q of upstream %s names no full nats-server version", tag, upstream)
	}
	return match[1], nil
}

func repoPath(file string) string {
	return path.Join("packages/envoy/internal/testnats", file)
}

// Three containers of HubImage form one JetStream cluster, as the clustered hub's servers do: a
// client of each member reaches that member, a server of the nats-server version HubImage's row of
// .github/ci-images.yaml names, and a stream of three copies has one on each member, a leader and
// two current replicas.
// MoveStreamLeader hands the stream's lead to each member in turn. With the leader on member 0, a
// stopped member 2 leaves the other two storing writes, and once it starts again on its store the
// stream holds three current copies again; a paused member 1 is the same until it is unpaused.
func TestThreeHubImageServersFormOneJetStreamCluster(t *testing.T) {
	upstream, hub := hubServerVersion(t)
	cluster := StartImageCluster(t, HubImage, 3, "")
	for i, url := range cluster.URLs() {
		conn := Connect(t, url)
		version, name := conn.ConnectedServerVersion(), conn.ConnectedServerName()
		conn.Close()
		if version != hub || name != cluster.Name(i) {
			t.Fatalf("member %d's URL reached server %q of nats-server %s, want %q of the hub's %s (HubImage, whose %s row is %s)",
				i, name, version, cluster.Name(i), hub, repoPath(ciImagesFile), upstream)
		}
	}

	const stream = "IMAGE_CLUSTER"
	conn := Connect(t, cluster.Member(0).URL())
	defer conn.Close()
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{"image.cluster.>"}, Storage: natsgo.FileStorage, Replicas: 3}); err != nil {
		t.Fatalf("make %s with three copies: %v", stream, err)
	}
	info := AwaitStreamCopies(t, js, stream, 3)
	copies := []string{info.Cluster.Leader}
	for _, peer := range info.Cluster.Replicas {
		copies = append(copies, peer.Name)
	}
	slices.Sort(copies)
	if want := []string{cluster.Name(0), cluster.Name(1), cluster.Name(2)}; !slices.Equal(copies, want) {
		t.Fatalf("%s's copies are on %v, want one on each of %v", stream, copies, want)
	}
	for i := range 3 {
		cluster.MoveStreamLeader(t, stream, i)
	}

	cluster.MoveStreamLeader(t, stream, 0)
	publish := func(when string) {
		t.Helper()
		if _, err := js.Publish("image.cluster.write", []byte(when), natsgo.MsgId(when), natsgo.Context(Context(t))); err != nil {
			t.Fatalf("store a write %s: %v", when, err)
		}
	}
	publish("with every member running")

	cluster.Member(2).Stop(t)
	cluster.AwaitReady(t)
	publish("with member 2 stopped")
	cluster.Member(2).Start(t)
	cluster.AwaitReady(t)
	AwaitStreamCopies(t, js, stream, 3)

	cluster.Member(1).Pause(t)
	publish("with member 1 paused")
	cluster.Member(1).Unpause(t)
	cluster.AwaitReady(t)
	if info := AwaitStreamCopies(t, js, stream, 3); info.State.Msgs != 3 {
		t.Fatalf("%s holds %d writes once every member serves again, want the 3 stored", stream, info.State.Msgs)
	}
}
