package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func handbackTestReads() jobj {
	delivery := func(id, consumer, receiver string, at time.Duration) jobj {
		return jobj{"event_id": id, "receiver": receiver, "consumer": consumer, "stream_seq": 100, "count": 1, "at": jt(at)}
	}
	socket := func(moment string, exists bool, state, queued int, at time.Duration) jobj {
		return jobj{"moment": moment, "at": jt(at), "exists": exists, "tcp_state": state, "tx_queue": queued}
	}
	return jobj{
		"client_send_queue": []any{
			socket("acknowledged", true, 1, 1800, 60*time.Second), socket("handed_back", true, 1, 2000, 61*time.Second), socket("taken_over", false, 0, 0, 66*time.Second),
		},
		"handed_back": jlist("e1", "e2"),
		"durable_created": []any{
			jobj{"consumer": "_INBOX.A", "receiver": "holder", "created_at": jt(30 * time.Second)},
			jobj{"consumer": "_INBOX.B", "receiver": "standby", "created_at": jt(65 * time.Second)},
		},
		"deliveries": []any{
			delivery("e1", "_INBOX.A", "holder", 50*time.Second), delivery("e2", "_INBOX.A", "holder", 50*time.Second),
			delivery("e1", "_INBOX.B", "standby", 66*time.Second), delivery("e2", "_INBOX.B", "standby", 66*time.Second),
		},
		"naks":          []any{},
		"severed_lines": []any{jobj{"line": 40, "level": "WARN", "msg": handbackSevered, "attrs": jobj{"name": "delivery-jobs"}}},
	}
}

func handbackTestRecord(file string) jobj {
	m := madeDrives(file).jobj()
	d := driveRecord(m, handbackDrive)
	for _, read := range d["reads"].([]any) {
		d[read.(jobj)["name"].(string)] = read.(jobj)["value"]
	}
	return m
}

func handbackTestDrive(m jobj) jobj { return m["drives"].(jobj)[handbackDrive].([]any)[0].(jobj) }

func setHandbackTestRead(m jobj, name string, value any) {
	d := handbackTestDrive(m)
	d[name] = value
	for _, read := range d["reads"].([]any) {
		if read.(jobj)["name"] == name {
			read.(jobj)["value"] = value
		}
	}
}

func handbackTestParent(m jobj) {
	deliveries := handbackTestDrive(m)["deliveries"].([]any)
	again := jobj{"event_id": "e1", "receiver": "standby", "consumer": "_INBOX.B", "stream_seq": 100, "count": 2, "at": jt(68 * time.Second)}
	setHandbackTestRead(m, "deliveries", append(slices.Clone(deliveries), again))
	setHandbackTestRead(m, "naks", []any{
		jobj{"event_id": "e1", "stream_seq": 100, "count": 1, "at": jt(67 * time.Second)},
		jobj{"event_id": "e2", "stream_seq": 101, "count": 1, "at": jt(67 * time.Second)},
	})
	setHandbackTestRead(m, "severed_lines", []any{})
	sockets := slices.Clone(handbackTestDrive(m)["client_send_queue"].([]any))
	sockets[2] = jobj{"moment": "taken_over", "at": jt(66 * time.Second), "exists": true, "tcp_state": 4, "tx_queue": 2001}
	setHandbackTestRead(m, "client_send_queue", sockets)
}

// drives.handback passes only on the evidence that a fixed build leaves: naks held in the client's
// own send queue, the connection severed, no nak once the standby created the durable again, and one
// delivery of each message by the standby's consumer. Any part that is missing, or that a build
// without the fix leaves, fails it.
func TestTheHandbackClauseReadsWhatBecameOfEachMessage(t *testing.T) {
	t.Parallel()
	base := func() jobj { return handbackTestRecord("runs/h-v-drive-3ee43257.yaml") }
	set := func(name string, value any) func(jobj) {
		return func(m jobj) { setHandbackTestRead(m, name, value) }
	}
	drop := func(name string, keep func(jobj) bool) func(jobj) {
		return func(m jobj) {
			setHandbackTestRead(m, name, slices.DeleteFunc(slices.Clone(handbackTestDrive(m)[name].([]any)), func(v any) bool { return !keep(v.(jobj)) }))
		}
	}
	checkJudgeRows(t, sideAJudges(), "h-v-drive-events", base, JudgeOptions{}, []judgeRow{
		{"no delivery at all", fails("drives.handback"), set("deliveries", []any{})},
		{"a build without the fix", fails("drives.handback"), handbackTestParent},
		{"a nak after the standby created the durable", fails("drives.handback"), set("naks", []any{
			jobj{"event_id": "e1", "stream_seq": 100, "count": 1, "at": jt(65 * time.Second)}})},
		{"a message the standby was delivered twice", fails("drives.handback"), func(m jobj) {
			deliveries := handbackTestDrive(m)["deliveries"].([]any)
			setHandbackTestRead(m, "deliveries", append(slices.Clone(deliveries), deliveries[2]))
		}},
		{"a second delivery whose first was not seen", fails("drives.handback"), func(m jobj) {
			handbackTestDrive(m)["deliveries"].([]any)[3].(jobj)["count"] = 2
		}},
		{"a message the standby was not delivered", fails("drives.handback"), drop("deliveries", func(d jobj) bool { return d["event_id"] != "e2" || d["receiver"] != "standby" })},
		{"a message the holder never had", fails("drives.handback"), drop("deliveries", func(d jobj) bool { return d["receiver"] != "holder" })},
		{"no message handed back", fails("drives.handback"), set("handed_back", []any{})},
		{"no severed connection", fails("drives.handback"), set("severed_lines", []any{})},
		{"a durable the standby never created", fails("drives.handback"), drop("durable_created", func(c jobj) bool { return c["receiver"] == "holder" })},
		{"no byte in the send queue before the loss", fails("drives.handback"), func(m jobj) {
			handbackTestDrive(m)["client_send_queue"].([]any)[1].(jobj)["tx_queue"] = 0
		}},
		{"no read of the socket after the loss", fails("drives.handback"), drop("client_send_queue", func(s jobj) bool { return s["moment"] != "taken_over" })},
		{"the drive at another build than its own", fails("drives.handback"), func(m jobj) { handbackTestDrive(m)["build"] = testHarnessCommit }},
		{"no read of the naks", fails("drives.handback"), func(m jobj) {
			d := handbackTestDrive(m)
			d["reads"] = slices.DeleteFunc(d["reads"].([]any), func(r any) bool { return r.(jobj)["name"] == "naks" })
		}},
	}, []string{"drives.handback", "drives.event-exists", "drives.no-loss", "drives.not-served", "drives.refusals"})
}

// The run at the fix's first parent is a pass of the check only while the drive shows that build's
// defect, and the drive's schema holds both builds' records.
func TestTheParentsRunDeclaresTheFailureItsBuildShows(t *testing.T) {
	t.Parallel()
	schema := resultsSchema(t, "#/$defs/handback_drive_record")
	valid := func(m jobj) {
		t.Helper()
		data, err := json.Marshal(handbackTestDrive(m))
		if err != nil {
			t.Fatal(err)
		}
		var value any
		if err := json.Unmarshal(data, &value); err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(value); err != nil {
			t.Errorf("the schema refuses the drive's record: %v", err)
		}
	}
	parent := handbackTestRecord("runs/h-v-drive-5cecedcd.yaml")
	valid(parent)
	if r := judgeOK(t, sideAJudges(), "h-v-drive-events", parent, JudgeOptions{}); r.Passed {
		t.Errorf("the parent's run passes on a record that shows no defect\n%s", verdictText(r))
	}
	handbackTestParent(parent)
	valid(parent)
	r := judgeOK(t, sideAJudges(), "h-v-drive-events", parent, JudgeOptions{})
	if !r.Passed || !slices.Equal(r.ExpectFail, []string{"drives.handback"}) || statusOf(r, "drives.handback") != ClauseFail {
		t.Fatalf("the parent's run reads %s (%s) on the record its build leaves\n%s", r.Status, r.Error, verdictText(r))
	}
	for _, v := range r.Clauses {
		if v.ID == "drives.handback" && (!strings.Contains(v.Detail, "2 naks reached the durable after the standby created it again") || !strings.Contains(v.Detail, "delivered 1 of its messages more than once, e1 2 times")) {
			t.Errorf("drives.handback fails for %q, want the naks after the create and the second delivery named", v.Detail)
		}
	}
}

// Both proof runs give the drive its build beside the head's programs, and nothing else.
func TestTheHandbackProofRunsDifferOnlyInTheDrivesBuild(t *testing.T) {
	t.Parallel()
	fix, parent := readCommittedRun(t, "runs/h-v-drive-3ee43257.yaml"), readCommittedRun(t, "runs/h-v-drive-5cecedcd.yaml")
	for _, row := range []struct {
		run        *RunFile
		commit     string
		expectFail []string
	}{
		{fix, "3ee4325799214f7590082f5772083c07ec901565", []string{}},
		{parent, "5cecedcd4336273c28541409396b0fd147b73450", []string{"drives.handback"}},
	} {
		i := slices.IndexFunc(row.run.Builds, func(b RunBuild) bool { return b.Drive == handbackDrive })
		if i < 0 || row.run.Builds[i].Program != programDispatch || row.run.Builds[i].Commit != row.commit || !slices.Equal(row.run.ExpectFail, row.expectFail) {
			t.Fatalf("the run builds %+v and expects %v to fail, want the drive's Dispatch at %s and %v", row.run.Builds, row.run.ExpectFail, row.commit, row.expectFail)
		}
		if row.run.DriveCoverage == nil || !slices.Equal(*row.run.DriveCoverage, []string{handbackDrive}) || !slices.Equal(runEventNames(row.run), []string{handbackDrive}) {
			t.Errorf("the run covers %v and names %v, want the drive alone", row.run.DriveCoverage, runEventNames(row.run))
		}
		row.run.Builds[i].Commit, row.run.ExpectFail = "", nil
	}
	if a, b := runTestYAML(t, fix), runTestYAML(t, parent); a != b {
		t.Errorf("the two runs differ in more than the drive's build and the expected failure:\n%s\n---\n%s", a, b)
	}
}

// NATS answers no read of a durable that is being created again, as the standby's take-over does. The
// drive asks again until its wait ends, so one read with no answer does not end it.
func TestTheHandbackDriveAsksAgainForADurableThatDidNotAnswer(t *testing.T) {
	t.Parallel()
	rig := newProfileServicesRig(t).work
	relay := testnats.StartUnansweredRelayOn(t, rig.conn.ConnectedUrl(), "$JS.API.CONSUMER.INFO."+bus.Stream+"."+bus.DispatchJobDurable)
	conn, err := nats.Connect(relay.URL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	intakes := &handbackIntakes{w: &loadWorkload{legacy: js}}
	if info, err := intakes.durable(t.Context()); info != nil || err != nil {
		t.Fatalf("a durable that nothing made reads %+v (%v), want none", info, err)
	}
	if _, err := rig.legacy.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: bus.DispatchJobDurable, DeliverSubject: nats.NewInbox(), AckPolicy: nats.AckExplicitPolicy}); err != nil {
		t.Fatal(err)
	}
	relay.Arm(1)
	var info *nats.ConsumerInfo
	if err := intakes.await(t.Context(), handbackStepWait, "no answer about the durable", func() (bool, error) {
		info, err = intakes.durable(t.Context())
		return info != nil, err
	}); err != nil || info.Name != bus.DispatchJobDurable {
		t.Fatalf("the durable reads %+v (%v) after one read with no answer, want it", info, err)
	}
}

// Each incarnation counts its deliveries from 1, so a delivery names its incarnation itself. One that
// reaches the harness once the next incarnation exists is still the first one's.
func TestADeliveryNamesTheIncarnationThatMadeIt(t *testing.T) {
	t.Parallel()
	const run = "load-drive-handback-1"
	created := time.Now().Add(-time.Minute)
	intakes := &handbackIntakes{run: run, consumers: []HandbackConsumer{
		{Consumer: "_INBOX.A", Receiver: "holder", CreatedAt: created},
		{Consumer: "_INBOX.B", Receiver: "standby", CreatedAt: created.Add(time.Second)},
	}}
	for _, sent := range []struct {
		event            string
		stream, consumer int
	}{{run + "-first-1", 100, 1}, {run + "-waiting-1", 101, 2}, {"another-message", 99, 1}, {run + "-waiting-1", 101, 2}} {
		intakes.tap.delivered(run, &nats.Msg{
			Reply: fmt.Sprintf("$JS.ACK.%s.%s.1.%d.%d.%d.0", bus.Stream, bus.DispatchJobDurable, sent.stream, sent.consumer, created.UnixNano()),
			Data:  fmt.Appendf(nil, `{"event_id":%q}`, sent.event), Sub: &nats.Subscription{},
		})
	}
	var got []string
	for _, delivery := range intakes.deliveries() {
		got = append(got, delivery.Consumer+" "+delivery.Receiver)
	}
	if want := []string{"_INBOX.A holder", "_INBOX.A holder", "_INBOX.B standby"}; !slices.Equal(got, want) {
		t.Errorf("the deliveries are of %q, want %q", got, want)
	}
}

type readsThenCalls struct {
	memoryStore
	read func()
}

func (s readsThenCalls) ReadObject(ctx context.Context, object, generation string) ([]byte, error) {
	defer s.read()
	return s.memoryStore.ReadObject(ctx, object, generation)
}

// The standby has the durable once its own log says that it took the hold. A new incarnation that
// the holder made is no take-over by the standby.
func TestTheStandbyHasTheDurableOnlyOnceItLoggedThatItTookTheHold(t *testing.T) {
	t.Parallel()
	const took = "dispatch delivery: took the intake's hold"
	store, subject := newMemoryStore(), nats.NewInbox()
	rig := newProfileServicesRig(t).work
	if _, err := rig.legacy.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: bus.DispatchJobDurable, DeliverSubject: subject, AckPolicy: nats.AckExplicitPolicy}); err != nil {
		t.Fatal(err)
	}
	conn, err := storetest.Open(t).Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(t.Context(), "insert into duty_holds (name, holder, token, expires_at) values ($1, gen_random_uuid(), $2, now() + interval '1 hour')", handbackHoldName, subject); err != nil {
		t.Fatal(err)
	}
	logged := func(id, msg string) *ProcessSpool {
		child := startSpool(t, store, id, fmt.Sprintf("cat <<'EOF'\n{\"level\":\"INFO\",\"msg\":%q,\"name\":%q}\nEOF\n", msg, bus.DispatchJobDurable))
		awaitSpool(t, child)
		return child
	}
	ctx, standbyLogRead := context.WithCancel(t.Context())
	defer standbyLogRead()
	intakes := &handbackIntakes{
		w:     &loadWorkload{legacy: rig.legacy, oc: &ObserverContext{Recorder: startedRecorder(t, readsThenCalls{store, standbyLogRead}, "handback", "pod-1", time.Now().UTC(), ExecutorLoad)}},
		watch: conn.Conn(), processes: []*ProcessSpool{logged("holder", took), logged("standby", handbackStandingBy)},
	}
	if err := intakes.bound(ctx, "standby"); !errors.Is(err, context.Canceled) || len(intakes.consumers) != 0 {
		t.Fatalf("the wait ended with %v and the durable recorded as %+v, want it to go on past the read of a log that names no hold", err, intakes.consumers)
	}
	intakes.processes[1] = logged("standby-took", took)
	if err := intakes.bound(t.Context(), "standby"); err != nil || len(intakes.consumers) != 1 || intakes.consumers[0].Consumer != subject || intakes.consumers[0].Receiver != "standby" {
		t.Fatalf("the durable is recorded as %+v (%v), want %s taken by the standby", intakes.consumers, err, subject)
	}
}

// A statement cut short by its limit closes its connection. The drive ends with that error at once:
// it stores no further message to be read by a watch that can see nothing.
func TestTheHandBackDriveEndsWithTheConnectionItWatchesThrough(t *testing.T) {
	t.Parallel()
	rig := newProfileServicesRig(t).work
	everything := func(string) bool { return true }
	watch := openMutePostgres(t, everything)
	if err := watch.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	intakes := &handbackIntakes{w: rig, run: "load-drive-handback-1", runs: openMutePostgres(t, everything), watch: watch}
	err := intakes.occupy(t.Context())
	info, infoErr := rig.legacy.StreamInfo(bus.Stream)
	if infoErr != nil {
		t.Fatal(infoErr)
	}
	if err == nil || !strings.Contains(err.Error(), "conn closed") || info.State.Msgs != 1 {
		t.Fatalf("the drive stored %d messages and ended with %v, want one message and the closed connection", info.State.Msgs, err)
	}
}

// The drive runs against two real Dispatch processes, a real NATS server and a real Postgres. A
// build that severs a pending hand-back shows the pass read behind the stalling proxy, and the head
// does. Behind the reading proxy, which takes the naks in, no build can hold them back, and the
// clause fails. The runs of the drive at the fix and at its first parent show that a build without
// the fix fails too.
//
// The hand-back's bytes are read from the kernel's send queue, so on a kernel that reports none
// (gVisor writes 0 for each) a row reads a queue made up from the bytes the naks take. It checks all
// else, and then skips, since it did not show where the bytes were.
//
// The drive refuses a hold that was lost too late for the holder's NATS client, whose own time no
// clock of the test can slow. A machine that is too slow for one try can be fast enough for the next,
// so on that answer alone the test makes the drive again, handbackTries times in all.
func TestTheHandbackDriveRunsOnRealDispatchProcesses(t *testing.T) {
	t.Parallel()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch", Dir: filepath.Join("..", ".."), Target: "./cmd/dispatch"})
	for _, row := range []struct {
		name, proxy string
		file        string
		status      ClauseStatus
		details     []string
	}{
		{"the head", "stalling", "runs/h-v-drive-3ee43257.yaml", ClausePass, nil},
		{"the head behind the reading proxy", "reading", "runs/controls/h-v-drive-events-reading-proxy.yaml", ClauseFail, []string{"left the client's own send queue"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			record, reports := runHandbackDrive(ctx, t, binary, row.proxy)
			m := handbackTestRecord(row.file)
			data, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			var drive jobj
			if err := json.Unmarshal(data, &drive); err != nil {
				t.Fatal(err)
			}
			var value any
			if err := json.Unmarshal(data, &value); err != nil {
				t.Fatal(err)
			}
			if err := resultsSchema(t, "#/$defs/handback_drive_record").Validate(value); err != nil {
				t.Errorf("the schema refuses the drive's record: %v", err)
			}
			drive["build"], drive["phase"] = handbackTestDrive(m)["build"], handbackTestDrive(m)["phase"]
			m["drives"] = jobj{handbackDrive: []any{drive}}
			r := judgeOK(t, sideAJudges(), "h-v-drive-events", m, JudgeOptions{})
			i := slices.IndexFunc(r.Clauses, func(v ClauseVerdict) bool { return v.ID == "drives.handback" })
			t.Logf("drives.handback: %s %s\n%s", r.Clauses[i].Status, r.Clauses[i].Detail, data)
			if r.Clauses[i].Status != row.status || !r.Passed {
				t.Errorf("drives.handback reads %s and the check %s, want %s and a pass of the run as its file declares it\n%s", r.Clauses[i].Status, r.Status, row.status, verdictText(r))
			}
			for _, detail := range row.details {
				if !strings.Contains(r.Clauses[i].Detail, detail) {
					t.Errorf("drives.handback fails for %q, want %q named", r.Clauses[i].Detail, detail)
				}
			}
			if !reports && !t.Failed() {
				t.Skip("this kernel writes no socket's send queue in /proc/net/tcp, so the drive read a made-up queue; all else held")
			}
		})
	}
}

const handbackTries = 3

func runHandbackDrive(ctx context.Context, t *testing.T, binary, proxy string) (EventRecord, bool) {
	t.Helper()
	for try := 1; ; try++ {
		record, reports, err := tryHandbackDrive(ctx, t, binary, proxy)
		if err == nil {
			return record, reports
		}
		if try == handbackTries || !onlyHoldLostLate(err) {
			t.Fatalf("try %d: the drive was %s: %v", try, record.Outcome, err)
		}
		t.Logf("try %d: the machine was too slow, so the drive is made again: %s", try, *record.Error)
	}
}

// onlyHoldLostLate is whether err is errHoldLostLate with no other error joined to it. The drive joins
// a failure to end its programs, and another try must not hide that.
func onlyHoldLostLate(err error) bool {
	for err != errHoldLostLate {
		switch wrapping := err.(type) {
		case interface{ Unwrap() error }:
			err = wrapping.Unwrap()
		case interface{ Unwrap() []error }:
			joined := wrapping.Unwrap()
			if len(joined) != 1 {
				return false
			}
			err = joined[0]
		default:
			return false
		}
	}
	return true
}

func tryHandbackDrive(ctx context.Context, t *testing.T, binary, proxy string) (record EventRecord, reports bool, err error) {
	t.Helper()
	run := newWorkloadTestRun(ctx, t, nil)
	run.effective.Run.Knobs = map[string]any{"handback_proxy": proxy}
	w := newLoadWorkload(&ObserverContext{
		Run: run.effective, WorkDir: t.TempDir(),
		Recorder: startedRecorder(t, run.store, "handback", "pod-1", time.Now().UTC(), ExecutorLoad),
	}, run.options)
	w.secret, w.apiToken, w.webhookSecret = authTestPassword, "load-api-token", "load-webhook-secret"
	w.opts.ReadyTimeout, w.opts.HTTP = defaultReadyTimeout, &http.Client{Timeout: 10 * time.Second, Transport: pooledTransport()}
	w.opts.Command = func(_ context.Context, name string, args ...string) *exec.Cmd {
		if filepath.Base(name) == programDispatch {
			name = binary
		}
		return exec.Command(name, args...)
	}
	_, err = w.prepareCluster(ctx)
	if w.conn != nil {
		t.Cleanup(w.conn.Close)
	}
	if err != nil {
		t.Fatal(err)
	}
	database := storetest.Open(t)
	w.dsn = database.Pool.Config().ConnString()
	database.Pool.Close()

	hooks := w.driveHooks(&EventContext{}, &workloadSessions{work: w})
	if reports = kernelReportsSendQueues(t); !reports {
		var added uint64
		handBack := hooks.Handback.HandBack
		hooks.Handback.HandBack = func(ctx context.Context) (uint64, error) {
			naks, err := handBack(ctx)
			added = naks
			return naks, err
		}
		hooks.ProcNetTCP = func(context.Context) ([]byte, error) {
			live, err := os.ReadFile("/proc/net/tcp")
			if err != nil || proxy == "reading" {
				return live, err
			}
			entries, err := ParseProcNetTCP(live)
			for i := range entries {
				entries[i].TxQueue = 1024 + added
			}
			return procNetTCPText(entries...), err
		}
	}
	record, err = RunEvent(WithDriveHooks(ctx, hooks), &EventContext{}, ScheduledEvent{Name: handbackDrive, Phase: "drives"})
	if err != nil {
		reader := ObjectReader(run.store)
		for id, child := range w.children {
			output, _ := child.Snapshot(ctx, reader)
			err = fmt.Errorf("%w\n--- %s\n%s", err, id, output)
		}
	}
	return record, reports, err
}
