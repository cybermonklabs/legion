//go:build natslive

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest/driver"
	"github.com/sjawhar/envoy/internal/testwait"
)

func tmpDay(t *testing.T, short time.Duration) string {
	t.Helper()
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	began := from.Add(20*time.Hour - short)
	sessions := []string{"stays", "changes", "ends", "comes"}
	var records []fanouttest.ReplayRecord
	list := func(after time.Duration, session, kind string, topics ...string) {
		records = append(records, fanouttest.ReplayRecord{List: &fanouttest.ReplayList{Time: began.Add(after), Session: session, Kind: kind, Topics: append([]string{}, topics...)}})
	}
	seq, copies := uint64(0), int64(0)
	message := func(after time.Duration, project string, to ...int32) {
		seq, copies = seq+1, copies+int64(len(to))
		records = append(records, fanouttest.ReplayRecord{Message: &fanouttest.ReplayMessage{Seq: seq, Time: began.Add(after), Source: "dispatch", DataBytes: 900,
			Subject: "notifications.dispatch.issue." + project + "." + project + "-1.comment.created", HeaderNames: []string{"Nats-Msg-Id"}, To: to}})
	}
	for _, session := range sessions[:3] {
		list(-time.Hour, session, fanouttest.ListKind, "notifications.dispatch.issue.DEMO.>")
	}
	const step = 100 * time.Millisecond
	at := step
	for ; at < short; at += step {
		message(at, "DEMO", 0, 1, 2)
		message(at, "OTHER")
	}
	list(short, "changes", fanouttest.ListKind, "notifications.dispatch.issue.OTHER.>")
	list(short, "ends", fanouttest.OwnEndKind)
	list(short, "comes", fanouttest.ListKind, "notifications.dispatch.issue.DEMO.>")
	for at = short + step/2; at < 2*short; at += step {
		message(at, "DEMO", 0, 3)
		message(at, "OTHER", 1)
	}
	records = slices.Concat([]fanouttest.ReplayRecord{{Header: &fanouttest.ReplayHeader{Form: fanouttest.ReplayForm, From: from, To: from.Add(24 * time.Hour), LogFirstSeq: 1, LogEndSeq: seq + 1, Sessions: sessions}}},
		records, []fanouttest.ReplayRecord{{End: &fanouttest.ReplayEnd{Messages: int64(seq), Lists: 6, Copies: copies}}})
	path := filepath.Join(t.TempDir(), "day.zst")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	packed, err := zstd.NewWriter(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range records {
		if err := json.NewEncoder(packed).Encode(record); err != nil {
			t.Fatal(err)
		}
	}
	if err := packed.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTmpPlayBesideTheRealServices(t *testing.T) {
	t.Run("there", func(t *testing.T) { tmpPlay(t, "busiest-1h", 48-sets) })
	t.Run("away", func(t *testing.T) { tmpPlay(t, "before-return-4h", 48) })
}

func tmpPlay(t *testing.T, arrangement string, here int64) {
	const sessions, short = 48, 8 * time.Second
	s := startServers(t, 64<<20)
	s.startsFanout()
	s.startsReadService()
	dir, day := t.TempDir(), tmpDay(t, short)
	pace := filepath.Join(dir, "pace")
	if said, err := exec.Command("go", "build", "-o", pace, "../pace").CombinedOutput(); err != nil {
		t.Fatalf("build pace: %v\n%s", err, said)
	}
	t.Setenv("PACE_WORD", word)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	d := &drivers{t: t, s: s, owed: map[mail]bool{}, ids: map[mail]string{}}
	for i := range 2 {
		out := filepath.Join(dir, fmt.Sprintf("record-%d", i))
		c := exec.CommandContext(context.Background(), self, "run", "-listen=127.0.0.1:0", "-out="+out, "-servers="+strings.Join(s.urls, ","),
			"-replay="+day, "-arrangement="+arrangement, "-short-play="+short.String(), fmt.Sprintf("-sessions=%d", sessions), fmt.Sprintf("-share=%d/2", i))
		c.Env = append(os.Environ(), asDriver+"=1")
		said, err := c.StderrPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		lines := bufio.NewReader(said)
		first, err := lines.ReadString('\n')
		_, at, isFound := strings.Cut(strings.TrimSpace(first), "commands at ")
		if err != nil || !isFound {
			rest, _ := io.ReadAll(lines)
			t.Fatalf("driver %d says %q%s (%v)", i, first, rest, err)
		}
		ended := make(chan error, 1)
		go func() {
			_, _ = io.ReadAll(lines)
			ended <- c.Wait()
		}()
		t.Cleanup(func() { _ = c.Process.Kill() })
		d.at, d.records, d.done, d.ended = append(d.at, at), append(d.records, out), append(d.done, c), append(d.ended, ended)
	}
	d.tell(driver.AskCome)
	d.waits("the sessions to sign in", func(state driver.State) bool { return state.SignedIn == here })
	for _, name := range []string{"stays", "changes", "ends"} {
		d.lists("the first list", name, follows("DEMO"))
	}
	isAway := here == sessions
	if isAway {
		d.tell(driver.AskLeave)
	}
	runs := func(args ...string) (code int, said string) {
		out, err := exec.Command(pace, args...).CombinedOutput()
		if exit, ok := err.(*exec.ExitError); ok {
			return exit.ExitCode(), string(out)
		} else if err != nil {
			t.Fatal(err)
		}
		return 0, string(out)
	}
	play := filepath.Join(dir, "play")
	type result struct {
		code int
		said string
	}
	over := make(chan result, 1)
	go func() {
		code, said := runs("play", "-servers="+strings.Join(s.urls, ","), "-without-lists", "-replay="+day, "-out="+play, "-arrangement="+arrangement, "-short-play="+short.String(),
			"-job-ends="+time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		over <- result{code, said}
	}()
	began := testwait.UntilPolling(t, 50*time.Millisecond, "began.txt", func() (string, bool) {
		raw, err := os.ReadFile(filepath.Join(play, "began.txt"))
		return strings.TrimSpace(string(raw)), err == nil && len(raw) > 0
	})
	t.Logf("began.txt says %s, %s ago", began, func() time.Duration { at, _ := time.Parse(time.RFC3339Nano, began); return time.Since(at) }())
	if !isAway {
		d.tell("-began="+began, driver.AskPlay)
	}
	r := <-over
	t.Logf("pace play: exit %d\n%s", r.code, r.said)
	if isAway {
		d.tell(driver.AskCome)
		d.waits("the sessions to have their mail", func(state driver.State) bool { return state.Returning == 0 && state.Here == sessions })
	} else {
		d.lists("the other topic", "changes", follows("OTHER"))
		d.lists("the own end", "ends", func(e listentry.Entry) bool { return e.Kind() == listentry.OwnEnd })
	}
	d.ends()
	t.Logf("the library's words: %v", d.words())
	judge := func(hosts ...string) {
		code, said := runs("judge", "-record="+filepath.Join(play, "record.json.gz"), "-replay="+day, "-driver-record="+strings.Join(hosts, ","), "-out="+play)
		t.Logf("pace judge beside %d records: exit %d\n%s", len(hosts), code, said)
	}
	judge(d.records...)
	judge(dir)
}
