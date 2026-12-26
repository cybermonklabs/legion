//go:build natslive

package testnats

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

var imageVersion = regexp.MustCompile(`^([0-9]+\.[0-9]+\.[0-9]+)(-[a-z0-9.]+)?$`)

func hubServerVersion(t *testing.T) (upstream, version string) {
	t.Helper()
	if _, _, ok := strings.Cut(HubImage, "@"); !ok {
		t.Fatalf("HubImage %s names no digest", HubImage)
	}
	version, err := natsImageVersion(HubImage)
	if err != nil {
		t.Fatalf("HubImage: %v", err)
	}
	return HubImage, version
}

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

func TestThreeHubImageServersFormOneJetStreamCluster(t *testing.T) {
	upstream, hub := hubServerVersion(t)
	cluster := StartImageCluster(t, HubImage, 3, "")
	for i, url := range cluster.URLs() {
		conn := Connect(t, url)
		version, name := conn.ConnectedServerVersion(), conn.ConnectedServerName()
		conn.Close()
		if version != hub || name != cluster.Name(i) {
			t.Fatalf("member %d's URL reached server %q of nats-server %s, want %q of the hub's %s (HubImage %s)",
				i, name, version, cluster.Name(i), hub, upstream)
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
