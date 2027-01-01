//go:build bazel && unix

package testnats

import (
	"os"
	"path/filepath"
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

const anotherBuildEnv = "TESTNATS_ANOTHER_SERVER"

func TestEachServerOfARunOnAnotherServerIsThatFile(t *testing.T) {
	// Not parallel: t.Setenv.
	path := os.Getenv(anotherBuildEnv)
	if path == "" {
		t.Fatalf("%s names no server: run this test as //packages/envoy/internal/testnats:testnats_bazel_test", anotherBuildEnv)
	}
	nameServer(t, filepath.Join(os.Getenv("TEST_SRCDIR"), path))
	ownVersion, ownCommit := replacedRelease(t)
	announces := func(server *Server) string {
		t.Helper()
		version, commit := serverAnnounces(t, server.URL())
		if version == ownVersion || commit == "" || commit == ownCommit[:7] {
			t.Errorf("a server of a run on another server announces version %q and git_commit %q", version, commit)
		}
		return version + " at " + commit
	}

	one, url := Start(t)
	version := announces(one)
	js, err := Connect(t, url).JetStream(MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "ONE", Subjects: []string{"one"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish("one", []byte("kept")); err != nil {
		t.Fatal(err)
	}
	one.Stop(t)
	one.Start(t)
	if js, err = Connect(t, url).JetStream(MaxWait(t)); err != nil {
		t.Fatal(err)
	}
	if kept, err := js.GetMsg("ONE", 1); err != nil || string(kept.Data) != "kept" {
		t.Errorf("the server holds %v (%v) once it runs again on its store, want its message", kept, err)
	}

	cluster := StartCluster(t, 3)
	for i, member := range cluster.Servers {
		if got := announces(member); got != version {
			t.Errorf("member %s is %s, and one server alone %s", cluster.Name(i), got, version)
		}
	}
	cluster.CreateKeyValue(t, Connect(t, cluster.URL()), &natsgo.KeyValueConfig{Bucket: "three", Replicas: 3})
	cluster.CreateStream(t, natsgo.StreamConfig{Name: "THREE", Subjects: []string{"three"}, Replicas: 3})
	ack, err := cluster.JetStream(t).Publish("three", nil)
	if err != nil {
		t.Fatal(err)
	}
	cluster.AwaitStreamStored(t, "$G", "THREE", 3, ack.Sequence)
	if last := cluster.AwaitAgreedStreamLeader(t, "THREE"); last != ack.Sequence {
		t.Errorf("the members' leader holds the stream to %d, want %d", last, ack.Sequence)
	}
}
