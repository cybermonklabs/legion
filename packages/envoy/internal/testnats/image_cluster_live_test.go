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
)

// imagesFile and tagsFile work from the package directory under go test and in Bazel's runfiles.
const (
	imagesFile = "../../../../bazel/images/images.MODULE.bazel"
	tagsFile   = "../../../../bazel/images/tags.bzl"
)

var (
	ociPull       = regexp.MustCompile(`(?ms)^oci\.pull\(\n(.*?)^\)`)
	pullAttribute = regexp.MustCompile(`(?m)^\s+([a-z_]+) = "([^"]*)",$`)
	imageTags     = regexp.MustCompile(`(?ms)^IMAGE_TAGS = \{\n(.*?)^\}`)
	imageTag      = regexp.MustCompile(`(?m)^\s+"([^"]+)": "([^"]+)",$`)
	natsTag       = regexp.MustCompile(`^nats-([0-9]+\.[0-9]+\.[0-9]+)(-[a-z0-9.]+)?-([0-9a-f]{8})$`)
)

// hubImageRow is HubImage's row of bazel/images: the oci.pull of images.MODULE.bazel whose digest
// is HubImage's, which must pull HubImage's repository; its loader; the tag tags.bzl's IMAGE_TAGS
// loads it under, whose release must be HubImage's tag; and the nats-server version it names.
func hubImageRow(t *testing.T) (loader, tag, version string) {
	t.Helper()
	reference, digest, ok := strings.Cut(HubImage, "@")
	if !ok {
		t.Fatalf("HubImage %s names no digest", HubImage)
	}
	repository, hubTag := reference, ""
	if i := strings.LastIndex(reference, ":"); i > strings.LastIndex(reference, "/") {
		repository, hubTag = reference[:i], reference[i+1:]
	}
	var names []string
	var row map[string]string
	for _, block := range ociPull.FindAllStringSubmatch(readRepoFile(t, imagesFile), -1) {
		pull := map[string]string{}
		for _, attribute := range pullAttribute.FindAllStringSubmatch(block[1], -1) {
			pull[attribute[1]] = attribute[2]
		}
		if pull["digest"] == digest {
			names, row = append(names, pull["name"]), pull
		}
	}
	if len(names) != 1 {
		t.Fatalf("%s holds %d oci.pull rows whose digest is HubImage's %s, want exactly one: %q", repoPath(imagesFile), len(names), digest, names)
	}
	if row["image"] != repository {
		t.Fatalf("the %s row %s of HubImage pulls %s, not HubImage's repository %s", repoPath(imagesFile), row["name"], row["image"], repository)
	}
	loader = "//bazel/images:" + row["name"]
	table := imageTags.FindStringSubmatch(readRepoFile(t, tagsFile))
	if table == nil {
		t.Fatalf("%s holds no IMAGE_TAGS table", repoPath(tagsFile))
	}
	for _, entry := range imageTag.FindAllStringSubmatch(table[1], -1) {
		if entry[1] == loader {
			tag = entry[2]
		}
	}
	if tag == "" {
		t.Fatalf("%s's IMAGE_TAGS gives HubImage's loader %s no tag", repoPath(tagsFile), loader)
	}
	version, release, err := natsTagRelease(tag, digest)
	if err != nil {
		t.Fatalf("the %s tag of HubImage's loader %s: %v", repoPath(tagsFile), loader, err)
	}
	if hubTag != release {
		t.Fatalf("HubImage %s is tagged %q, not %s, the release the %s tag %s of its loader %s names", HubImage, hubTag, release, repoPath(tagsFile), tag, loader)
	}
	return loader, tag, version
}

// natsTagRelease reads tag, a tag of IMAGE_TAGS for the pull of a nats image whose digest is
// digest: nats-, then the full nats-server version, the image's variant (the two its release, as a
// tag of the nats image names it), and the first eight hex digits of digest.
func natsTagRelease(tag, digest string) (version, release string, err error) {
	match := natsTag.FindStringSubmatch(tag[strings.LastIndex(tag, ":")+1:])
	if match == nil {
		return "", "", fmt.Errorf("%s names no full nats-server version of a nats image", tag)
	}
	if want := strings.TrimPrefix(digest, "sha256:")[:8]; match[3] != want {
		return "", "", fmt.Errorf("%s ends in %s, not %s, the start of the pull's digest %s", tag, match[3], want, digest)
	}
	return match[1], match[1] + match[2], nil
}

func readRepoFile(t *testing.T, file string) string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s: %v", repoPath(file), err)
	}
	return string(data)
}

func repoPath(file string) string {
	return path.Join("packages/envoy/internal/testnats", file)
}

// Three containers of HubImage form one JetStream cluster, as the clustered hub's servers do: a
// client of each member reaches that member, a server of the nats-server version the tag of
// HubImage's row of bazel/images names, and a stream of three copies has one on each member, a
// leader and two current replicas. Under Bazel the members run the tag the target loaded that row
// under (LoadedHubImage).
// MoveStreamLeader hands the stream's lead to each member in turn. With the leader on member 0, a
// stopped member 2 leaves the other two storing writes, and once it starts again on its store the
// stream holds three current copies again; a paused member 1 is the same until it is unpaused.
func TestThreeHubImageServersFormOneJetStreamCluster(t *testing.T) {
	loader, tag, hub := hubImageRow(t)
	image := LoadedHubImage(t)
	if image != HubImage && image != tag {
		t.Fatalf("the test starts %s, neither HubImage %s nor %s, the tag of its loader %s", image, HubImage, tag, loader)
	}
	cluster := StartImageCluster(t, image, 3, "")
	for i, url := range cluster.URLs() {
		conn := Connect(t, url)
		version, name := conn.ConnectedServerVersion(), conn.ConnectedServerName()
		conn.Close()
		if version != hub || name != cluster.Name(i) {
			t.Fatalf("member %d's URL reached server %q of nats-server %s, want %q of the hub's %s (%s, HubImage's %s row %s, tagged %s)",
				i, name, version, cluster.Name(i), hub, image, repoPath(imagesFile), loader, tag)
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
