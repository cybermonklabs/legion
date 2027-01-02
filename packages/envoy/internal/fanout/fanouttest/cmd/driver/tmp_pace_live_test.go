//go:build natslive

package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest/driver"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest/pace"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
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
	const step, near = 100 * time.Millisecond, time.Second
	pace := func(at time.Duration) time.Duration {
		if (at - short).Abs() < near {
			return step
		}
		return 5 * step
	}
	at := step
	for ; at < short; at += pace(at) {
		message(at, "DEMO", 0, 1, 2)
		if pace(at) == step {
			message(at, "OTHER")
		}
	}
	list(short, "changes", fanouttest.ListKind, "notifications.dispatch.issue.OTHER.>")
	list(short, "ends", fanouttest.OwnEndKind)
	list(short, "comes", fanouttest.ListKind, "notifications.dispatch.issue.DEMO.>")
	for at = short + step/2; at < 2*short; at += pace(at) {
		message(at, "DEMO", 0, 3)
		if pace(at) == step {
			message(at, "OTHER", 1)
		}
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
	t.Run("there", func(t *testing.T) { tmpPlay(t, "busiest-1h", 48-sets, "") })
	t.Run("away", func(t *testing.T) { tmpPlay(t, "before-return-4h", 48, "") })
}

func tmpServers(t *testing.T) (*servers, *testnats.Cluster) {
	keys := testnats.NewCalloutKeys(t)
	seed, admin := testnats.User(t)
	cluster := testnats.StartClusterConfigWithSeed(t, 3, testnats.CalloutAuthorization(keys, testnats.StaticUser{
		NKey: admin, Publish: []string{">"}, Subscribe: []string{">"},
	})+fmt.Sprintf("\nno_auth_user: %s\n", admin), seed)
	s := &servers{t: t, urls: cluster.URLs(), token: filepath.Join(t.TempDir(), "token")}
	s.conn = testnats.Connect(t, cluster.URL(), func(o *nats.Options) error {
		o.AllowReconnect, o.MaxReconnect = true, -1
		return nil
	})
	t.Cleanup(s.conn.Close)
	var err error
	if s.js, err = s.conn.JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatal(err)
	}
	s.makesStores(64 << 20)
	s.givesToken("e30." + base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, time.Now().Add(24*time.Hour).Unix())) + ".c2ln")
	s.admits(s.urls[0], keys)
	return s, cluster
}

func tmpLeader(s *servers, stream string) string {
	return testwait.UntilPolling(s.t, 200*time.Millisecond, "a leader of "+stream, func() (string, bool) {
		info, err := s.js.StreamInfo(stream)
		if err != nil || info.Cluster == nil {
			return "", false
		}
		return info.Cluster.Leader, info.Cluster.Leader != ""
	})
}

// tmpStop stops the server that leads the mailboxes and not the log.
func tmpStop(s *servers, cluster *testnats.Cluster, how string) string {
	log := tmpLeader(s, bus.Stream)
	name := testwait.UntilPolling(s.t, 500*time.Millisecond, "another leader of the mailboxes", func() (string, bool) {
		if at := tmpLeader(s, native.MailboxStream); at != log {
			return at, true
		}
		_, _ = s.conn.Request("$JS.API.STREAM.LEADER.STEPDOWN."+native.MailboxStream, nil, 2*time.Second)
		return "", false
	})
	i := cluster.Member(name)
	plain, err := nats.Connect(cluster.Servers[i].URL(), nats.NoReconnect())
	if err != nil {
		s.t.Fatal(err)
	}
	defer plain.Close()
	at := time.Now()
	if how == "Stop" {
		cluster.Servers[i].Stop(s.t)
	} else if err := cluster.Servers[i].LameDuck(); err != nil {
		s.t.Fatal(err)
	}
	down := time.Now()
	cluster.Servers[i].Start(s.t)
	up := time.Now()
	cluster.AwaitReady(s.t)
	for _, stream := range []string{bus.Stream, native.MailboxStream} {
		cluster.AwaitReplicated(s.t, stream)
	}
	back := time.Now()
	s.t.Logf("%s of server %s (log led by %s) at %s: down %s later, answers %s later, all current %s later; a connection with NoReconnect to it is then closed: %v", how, name, log, at.Format(time.RFC3339Nano), down.Sub(at), up.Sub(at), back.Sub(at), plain.IsClosed())
	return fmt.Sprintf("%s,%s,%s", name, at.UTC().Format(time.RFC3339Nano), back.UTC().Format(time.RFC3339Nano))
}

func tmpPlay(t *testing.T, arrangement string, here int64, how string) {
	const sessions, short = 48, 8 * time.Second
	s, cluster := tmpServers(t)
	s.startsFanout()
	s.startsReadService()
	dir, day := t.TempDir(), tmpDay(t, short)
	program := filepath.Join(dir, "pace")
	if said, err := exec.Command("go", "build", "-o", program, "../pace").CombinedOutput(); err != nil {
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
		out, err := exec.Command(program, args...).CombinedOutput()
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
		code, said := runs("play", "-servers="+strings.Join(s.urls, ","), "-replay="+day, "-out="+play, "-arrangement="+arrangement, "-short-play="+short.String(),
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
	stop := ""
	if how != "" {
		time.Sleep(3 * time.Second)
		stop = tmpStop(s, cluster, how)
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
	code, said := runs("judge", "-record="+filepath.Join(play, "record.json.gz"), "-replay="+day, "-driver-record="+strings.Join(d.records, ","), "-out="+play)
	t.Logf("pace judge before the drivers' end: exit %d\n%s", code, said)
	d.ends()
	code, said = runs("judge", "-record="+filepath.Join(play, "record.json.gz"), "-replay="+tmpDay(t, short+time.Second), "-driver-record="+strings.Join(d.records, ","), "-out="+play)
	t.Logf("pace judge beside another day: exit %d\n%s", code, said)
	code, said = runs("play", "-servers=nats://me:hidden@127.0.0.1:1", "-servers=127.0.0.1:1", "-replay="+day, "-out="+filepath.Join(dir, "none"), "-arrangement=busiest-1h", "-job-ends="+time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	t.Logf("pace play with a login in the first of two values: exit %d\n%s", code, said)
	code, said = runs("play", "-servers=127.0.0.1:1", "-replay="+day, "-out="+filepath.Join(dir, "none"), "-arrangement=burst", "-job-ends="+time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	t.Logf("pace play of burst: exit %d\n%s", code, said)
	t.Logf("the library's words: %v", d.words())
	judge := func(hosts ...string) {
		code, said := runs("judge", "-record="+filepath.Join(play, "record.json.gz"), "-replay="+day, "-driver-record="+strings.Join(hosts, ","), "-out="+play)
		t.Logf("pace judge beside %d records: exit %d\n%s", len(hosts), code, said)
	}
	judge(d.records...)
	whole := func(why string, spoil func(*pace.Record)) {
		rec, err := pace.OpenRecord(filepath.Join(play, "record.json.gz"), day)
		if err != nil {
			t.Fatal(err)
		}
		if err := rec.ReadHosts(d.records); err != nil {
			t.Fatal(err)
		}
		rec.Result.Arrangement.Short = false
		spoil(rec)
		judgedIn := t.TempDir()
		summary, err := rec.Judge(nil, judgedIn)
		if why == "as it is" && !isAway {
			tmpLate(t, filepath.Join(judgedIn, "copies.tsv.gz"), d.records)
		}
		t.Logf("judged as a whole play, %s: %v\n%s", why, err, summary)
	}
	whole("as it is", func(*pace.Record) {})
	whole("with a stop", func(rec *pace.Record) {
		at := rec.Result.Run.Started.Add(3 * time.Second)
		if err := rec.NoteStop("n2," + at.Format(time.RFC3339Nano) + "," + at.Add(time.Second).Format(time.RFC3339Nano)); err != nil {
			t.Error(err)
		}
	})
	whole("without the clocks", func(rec *pace.Record) { rec.Result.Servers.Clocks = nil })
	if isAway {
		rows, err := os.ReadFile(filepath.Join(d.records[0], "returns.tsv"))
		t.Logf("returns.tsv of the first driver, %v:\n%s", err, rows)
	}
	if err := os.Remove(filepath.Join(d.records[1], "returns.tsv")); err != nil {
		t.Fatal(err)
	}
	judge(d.records...)
	if how == "" {
		return
	}
	for _, told := range []string{stop, "n2," + strings.Split(stop, ",")[2] + "," + strings.Split(stop, ",")[1], "n2,2026-12-01T20:30:00Z,2026-12-01T20:31:00Z"} {
		code, said := runs("judge", "-record="+filepath.Join(play, "record.json.gz"), "-replay="+day, "-driver-record="+strings.Join(d.records, ","), "-server-stop="+told, "-out="+play)
		t.Logf("pace judge with the stop %s: exit %d\n%s", told, code, said)
	}
	raw, _ := os.ReadFile(filepath.Join(play, "result.json"))
	t.Logf("result.json names it: %v", strings.Contains(string(raw), `"server_stop"`))
}

func tmpLate(t *testing.T, path string, records []string) {
	signIns := map[string][]string{}
	for _, dir := range records {
		raw, err := os.ReadFile(filepath.Join(dir, "sign-ins.tsv"))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if f := strings.Split(line, "\t"); len(f) > 1 {
				signIns[f[0]] = append(signIns[f[0]], f[1])
			}
		}
	}
	raw, err := exec.Command("zcat", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 18 {
			continue
		}
		logged, _ := strconv.ParseInt(f[4], 10, 64)
		stored, _ := strconv.ParseInt(f[5], 10, 64)
		host, _ := strconv.ParseInt(f[17], 10, 64)
		if host == 0 || host-logged < 1_500_000_000 || f[6] == "1" {
			continue
		}
		var since []string
		for _, at := range signIns[f[0]] {
			n, _ := strconv.ParseInt(at, 10, 64)
			since = append(since, fmt.Sprintf("%.3f", float64(logged-n)/1e9))
		}
		t.Logf("slow: %s log %s: in the mailbox after %.3f s, at the host %.3f s after that; logged %v s after its sign-ins", f[0], f[3], float64(stored-logged)/1e9, float64(host-stored)/1e9, since)
	}
}
