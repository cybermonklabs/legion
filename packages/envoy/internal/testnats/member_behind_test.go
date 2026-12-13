//go:build unix

package testnats

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A member held behind keeps serving its clients from the stream's leader while its own copy takes
// none of the stream's writes: a write sent through it is stored, a leader read sent through it
// finds that write, and a direct get sent through it, which its own copy answers, says the subject
// holds nothing, read again and again through a span in which a copy that takes the stream's writes
// would have applied it. Once released, the member's copy holds the write.
func TestAMemberHeldBehindServesItsClientsFromTheLeaderWhileItsCopyStaysBehind(t *testing.T) {
	t.Parallel()
	const stream, subject = "HELD_BEHIND", "behind.record"
	cluster := StartCluster(t, 3)
	cluster.CreateStream(t, natsgo.StreamConfig{Name: stream, Subjects: []string{"behind.>"}, Storage: natsgo.FileStorage, Replicas: 3, AllowDirect: true})
	cluster.MoveStreamLeader(t, stream, 0)
	release := cluster.HoldMemberBehind(t, 2, "", stream)
	conn := Connect(t, cluster.Servers[2].URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on member %s: %v", cluster.Name(2), err)
	}

	ack, err := js.Publish(subject, []byte("written"))
	if err != nil {
		t.Fatalf("the write through member %s, held behind: %v", cluster.Name(2), err)
	}
	reply, err := conn.Request("$JS.API.STREAM.MSG.GET."+stream, []byte(`{"last_by_subj":"`+subject+`"}`), left(t))
	if err != nil {
		t.Fatalf("the leader read through member %s: %v", cluster.Name(2), err)
	}
	var read struct {
		Message *struct {
			Sequence uint64 `json:"seq"`
		} `json:"message"`
	}
	if err := json.Unmarshal(reply.Data, &read); err != nil || read.Message == nil || read.Message.Sequence != ack.Sequence {
		t.Fatalf("the leader read through member %s answered %s (%v), want the write at %d", cluster.Name(2), reply.Data, err, ack.Sequence)
	}
	direct, err := conn.Request("$JS.API.DIRECT.GET."+stream+"."+subject, nil, left(t))
	if err != nil {
		t.Fatalf("the direct get through member %s: %v", cluster.Name(2), err)
	}
	if status := direct.Header.Get("Status"); status != "404" {
		t.Fatalf("the direct get through member %s answered status %q with %q, want 404: its copy, held behind, holds no write", cluster.Name(2), status, direct.Data)
	}
	applied := make(chan string, 1)
	stop := make(chan struct{})
	reads := make(chan struct{})
	go func() {
		defer close(reads)
		every := time.NewTicker(20 * time.Millisecond)
		defer every.Stop()
		for {
			select {
			case <-stop:
				return
			case <-every.C:
			}
			if direct, err := conn.Request("$JS.API.DIRECT.GET."+stream+"."+subject, nil, time.Second); err == nil && direct.Header.Get("Status") != "404" {
				applied <- string(direct.Data)
				return
			}
		}
	}()
	endReads := sync.OnceFunc(func() {
		close(stop)
		<-reads
	})
	defer endReads()
	testwait.Quiet(t, "member "+cluster.Name(2)+"'s copy answering the write", applied, time.Second,
		"a copy holds no record of a write it never took, so only a span shows it took none; one that takes the stream's writes applies this one within milliseconds of the members that acknowledged it")
	endReads()

	release()
	after := Connect(t, cluster.Servers[2].URL())
	t.Cleanup(after.Close)
	direct, err = after.Request("$JS.API.DIRECT.GET."+stream+"."+subject, nil, left(t))
	if err != nil {
		t.Fatalf("the direct get through member %s after the release: %v", cluster.Name(2), err)
	}
	if string(direct.Data) != "written" {
		t.Fatalf("the direct get through member %s after the release answered %q (status %q), want the write", cluster.Name(2), direct.Data, direct.Header.Get("Status"))
	}
}
