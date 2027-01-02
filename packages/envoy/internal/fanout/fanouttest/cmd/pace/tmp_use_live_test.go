//go:build natslive

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

func TestUse(t *testing.T) {
	const sets = 10
	ctx, stop := context.WithCancel(testnats.Context(t))
	defer stop()
	cluster := testnats.StartCluster(t, 3)
	if err := fanouttest.MakeStores(ctx, cluster.URLs(), 1<<20); err != nil {
		t.Fatal(err)
	}
	conn := testnats.Connect(t, cluster.URL())
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	signIns := "session\tat_ns\trights\n"
	for set := range sets {
		session := fanouttest.SetName("a", set, sets)
		rights := fanouttest.FixtureContext("the rights of " + session)
		signIns += fmt.Sprintf("%s\t%d\t%s\n", session, time.Now().UnixNano(), rights)
		body, _ := json.Marshal(fanouttest.FixtureListEntry{Session: session, Kind: fanouttest.ListKind, Topics: []string{"notifications.agent." + session}, Context: rights, Change: 1})
		list := &nats.Msg{Subject: native.SessionListPrefix + session, Data: body, Header: nats.Header{fanouttest.FixtureListWriteHeader: {fmt.Sprintf("%032x", set+1)}}}
		if _, err := js.PublishMsg(list, nats.Context(ctx)); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = fanouttest.RunReplica(ctx, fanouttest.ReplicaConfig{URLs: cluster.URLs(), Process: "beside", LogFirst: 1, LogLast: 1 << 40, InstructionsFrom: time.Now(), GiveUp: 5 * time.Minute})
	}()
	if err := fanouttest.AwaitPlaces(ctx, cluster.URLs(), sets); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	replay := filepath.Join(t.TempDir(), "replay.zst")
	file, err := os.Create(replay)
	if err != nil {
		t.Fatal(err)
	}
	packed, _ := zstd.NewWriter(file)
	enc := json.NewEncoder(packed)
	_ = enc.Encode(fanouttest.ReplayRecord{Header: &fanouttest.ReplayHeader{Form: fanouttest.ReplayForm, From: day, To: day.Add(24 * time.Hour), Sessions: []string{"a"}}})
	_ = enc.Encode(fanouttest.ReplayRecord{List: &fanouttest.ReplayList{Time: day, Session: "a", Kind: fanouttest.ListKind, Topics: []string{"notifications.agent.a"}}})
	for i := range 3 {
		_ = enc.Encode(fanouttest.ReplayRecord{Message: &fanouttest.ReplayMessage{Seq: uint64(7 + i), Time: day.Add(20*time.Hour - 500*time.Millisecond + time.Duration(i)*time.Second), Subject: "notifications.agent.a", Source: "agent", DataBytes: 600, HeaderNames: []string{native.HeaderNatsMsgID}, To: []int32{0}}})
	}
	_ = enc.Encode(fanouttest.ReplayRecord{End: &fanouttest.ReplayEnd{Messages: 3, Lists: 1, Copies: 3}})
	_ = packed.Close()
	_ = file.Close()

	out := t.TempDir()
	args := []string{"-servers=" + strings.Join(cluster.URLs(), ","), "-without-lists", "-replay=" + replay, "-out=" + out, "-arrangement=busiest-1h", "-short-play=2s", "-job-ends=" + time.Now().Add(time.Hour).Format(time.RFC3339)}
	var said bytes.Buffer
	code := play(ctx, args, &said, &said)
	t.Logf("USE play exit %d\n%s", code, said.String())
	record := t.TempDir()
	_ = os.WriteFile(filepath.Join(record, "sign-ins.tsv"), []byte(signIns), 0o600)
	_ = os.WriteFile(filepath.Join(record, "messages.tsv"), []byte("session\tlog_seq\tgot_ns\treceipt_ns\n"), 0o600)
	said.Reset()
	code = judge([]string{"-record=" + filepath.Join(out, "record.json.gz"), "-replay=" + replay, "-driver-record=" + record, "-out=" + out}, &said, &said)
	t.Logf("USE judge exit %d\n%s", code, said.String())
	said.Reset()
	code = judge([]string{"-record=" + filepath.Join(out, "record.json.gz"), "-replay=" + replay, "-driver-record=" + t.TempDir(), "-out=" + out}, &said, &said)
	t.Logf("USE judge beside an empty directory exit %d\n%s", code, said.String())
	data, _ := os.ReadFile(filepath.Join(out, "result.json"))
	t.Logf("USE result.json %s", data)
	said.Reset()
	args[0] = "-servers=127.0.0.1:1"
	code = play(ctx, args, &said, &said)
	t.Logf("USE play at servers that are not there exit %d\n%s", code, said.String())
	said.Reset()
	args[0], args[3] = "-servers="+strings.Join(cluster.URLs(), ","), "-out="+t.TempDir()
	code = play(ctx, append(args, "-arrangement=before-return-4h"), &said, &said)
	t.Logf("USE play of the four hours exit %d\n%s", code, said.String())
	stop()
	<-done
}
