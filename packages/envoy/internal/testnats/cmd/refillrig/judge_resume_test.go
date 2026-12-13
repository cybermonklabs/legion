package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/store"
)

func TestListenerConnectionNameMatching(t *testing.T) {
	const (
		instance = "refill-resume"
		commit   = "7dfe5ab29021770e555774bbe15fb771f4adca89"
	)

	cases := []struct {
		name string
		conn string
		want bool
	}{
		{name: "unstamped build", conn: "envoy-listener refill-resume", want: true},
		{name: "stamped build", conn: "envoy-listener refill-resume legion@" + commit, want: true},
		{name: "different instance unstamped", conn: "envoy-listener refill-other", want: false},
		{name: "prefix-sharing instance unstamped", conn: "envoy-listener refill-resume-2", want: false},
		{name: "prefix-sharing instance stamped", conn: "envoy-listener refill-resume-2 legion@" + commit, want: false},
		{name: "empty build suffix", conn: "envoy-listener refill-resume legion@", want: false},
		{name: "space in build suffix", conn: "envoy-listener refill-resume legion@abc def", want: false},
		{name: "non-legion suffix", conn: "envoy-listener refill-resume extra", want: false},
		{name: "empty name", conn: "", want: false},
	}

	t.Run("reconnectedMember text log", func(t *testing.T) {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				line := proofLine{
					logLine: logLine{
						msg: fmt.Sprintf(`INFO envoy nats reconnected name=%q server="2 of 3"`, tc.conn),
					},
				}
				got := reconnectedMember(line, instance)
				want := 0
				if tc.want {
					want = 2
				}
				if got != want {
					t.Errorf("reconnectedMember(%q, %q) = %d, want %d", tc.conn, instance, got, want)
				}
			})
		}
	})

	t.Run("reconnectedMember JSON log", func(t *testing.T) {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				line := proofLine{
					logLine: logLine{msg: "envoy nats reconnected"},
					Name:    tc.conn,
					Server:  "3 of 3",
				}
				got := reconnectedMember(line, instance)
				want := 0
				if tc.want {
					want = 3
				}
				if got != want {
					t.Errorf("reconnectedMember(JSON %q, %q) = %d, want %d", tc.conn, instance, got, want)
				}
			})
		}
	})

	t.Run("readConnections connz", func(t *testing.T) {
		dir := t.TempDir()
		for i, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				payload := map[string]any{
					"now": time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
					"connections": []map[string]string{
						{"name": tc.conn},
					},
				}
				if err := writeJSON(filepath.Join(dir, fmt.Sprintf("connections-case-%d.json", i)), payload); err != nil {
					t.Fatal(err)
				}
				_, held, err := readConnections(dir, "case", i, instance)
				if err != nil {
					t.Fatal(err)
				}
				if held != tc.want {
					t.Errorf("readConnections(%q) held = %v, want %v", tc.conn, held, tc.want)
				}
			})
		}
	})

	t.Run("await client matcher", func(t *testing.T) {
		dir := t.TempDir()
		stamp := time.Date(2026, 12, 10, 12, 0, 5, 0, time.Local)
		afterNS := fmt.Sprintf("%d", stamp.Add(-time.Second).UnixNano())

		writeLog := func(name string, lines []string) string {
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return path
		}

		for _, tc := range []struct {
			name    string
			lines   []string
			wantErr bool
		}{
			{
				name: "unstamped build matches",
				lines: []string{
					fmt.Sprintf(`%s INFO envoy nats reconnected name="envoy-listener refill-resume" server="2 of 3"`, stamp.Format("2006/01/02 15:04:05")),
				},
			},
			{
				name: "stamped build matches after other instance",
				lines: []string{
					fmt.Sprintf(`%s INFO envoy nats reconnected name="envoy-listener refill-resume-2 legion@%s" server="2 of 3"`, stamp.Format("2006/01/02 15:04:05"), commit),
					fmt.Sprintf(`%s INFO envoy nats reconnected name="envoy-listener refill-resume legion@%s" server="2 of 3"`, stamp.Format("2006/01/02 15:04:05"), commit),
				},
			},
			{
				name: "different instance and malformed suffix do not match",
				lines: []string{
					fmt.Sprintf(`%s INFO envoy nats reconnected name="envoy-listener refill-resume-2" server="2 of 3"`, stamp.Format("2006/01/02 15:04:05")),
					fmt.Sprintf(`%s INFO envoy nats reconnected name="envoy-listener refill-resume legion@abc def" server="2 of 3"`, stamp.Format("2006/01/02 15:04:05")),
				},
				wantErr: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				path := writeLog(strings.ReplaceAll(tc.name, " ", "_")+".log", tc.lines)
				err := runAwait([]string{
					"-log", path,
					"-after-ns", afterNS,
					"-match", "envoy nats reconnected",
					"-client", instance,
					"-timeout", "15ms",
				})
				if tc.wantErr {
					if err == nil || !strings.Contains(err.Error(), "no line naming") {
						t.Errorf("runAwait error = %v, want timeout error naming unmatched line", err)
					}
				} else if err != nil {
					t.Errorf("runAwait failed: %v", err)
				}
			})
		}
	})
}

type resumeLogRecord struct {
	Time    string `json:"time"`
	Msg     string `json:"msg"`
	Outcome string `json:"outcome,omitempty"`
	Entries int    `json:"entries,omitempty"`
	From    uint64 `json:"from_revision,omitempty"`
	Markers int    `json:"delete_markers,omitempty"`
	Through uint64 `json:"through,omitempty"`
	First   uint64 `json:"first_seq,omitempty"`
	Cause   string `json:"cause,omitempty"`
}

type resumeFixture struct {
	connName      string
	failoverReads map[string][]resumeLogRecord
	outageReads   map[string][]resumeLogRecord
	gapReads      map[string][]resumeLogRecord
}

func makeStreamEvidence(at time.Time, msgs, first, last uint64, replicas int, group string) streamEvidence {
	info := nats.StreamInfo{
		Config: nats.StreamConfig{Replicas: replicas},
		State:  nats.StreamState{Msgs: msgs, FirstSeq: first, LastSeq: last},
	}
	if group != "" {
		info.Cluster = &nats.ClusterInfo{RaftGroup: group}
	}
	return streamEvidence{At: at.UnixNano(), ServerTime: at, Info: info}
}

func makeProcStat(pid int, state string, startTicks int) string {
	fields := make([]string, 20)
	fields[0] = state
	for i := 1; i < 19; i++ {
		fields[i] = "0"
	}
	fields[19] = fmt.Sprintf("%d", startTicks)
	return fmt.Sprintf("%d (listener) %s\n", pid, strings.Join(fields, " "))
}

func writeResumeEvidence(t *testing.T, mutate func(*resumeFixture)) string {
	t.Helper()
	dir := t.TempDir()

	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)
	tSeeded := base
	tInitWarm := base.Add(1 * time.Second)
	tBeforeSurface := base.Add(2 * time.Second)
	tConnFailover := base.Add(4 * time.Second)
	tFailover := base.Add(5 * time.Second)
	tReconnect := base.Add(6 * time.Second)
	tFailoverWarm := base.Add(7 * time.Second)
	tConnReconnected := base.Add(8 * time.Second)
	tOutagePause := base.Add(10 * time.Second)
	tOutageDisc := base.Add(17 * time.Second)
	tOutageStart := base.Add(18 * time.Second)
	tOutageEnd := base.Add(19 * time.Second)
	tOutageCont := base.Add(20 * time.Second)
	tOutageWarm := base.Add(21 * time.Second)
	tOutageSurface := base.Add(22 * time.Second)
	tGapPause := base.Add(25 * time.Second)
	tGapDisc := base.Add(32 * time.Second)
	tGapStart := base.Add(33 * time.Second)
	tGapEnd := base.Add(34 * time.Second)
	tGapCont := base.Add(35 * time.Second)
	tGapWarm := base.Add(36 * time.Second)
	tGapSurface := base.Add(37 * time.Second)

	const pid = 4242

	fix := &resumeFixture{
		connName: "envoy-listener refill-resume",
		failoverReads: map[string][]resumeLogRecord{
			"interests": {{Time: tFailoverWarm.Format(time.RFC3339Nano), Msg: "interest registry cache warm-up", Outcome: "resumed", From: 21001, Entries: 0}},
			"roles":     {{Time: tFailoverWarm.Format(time.RFC3339Nano), Msg: "role claims cache warm-up", Outcome: "resumed", From: 1001, Entries: 0}},
			"sessions":  {{Time: tFailoverWarm.Format(time.RFC3339Nano), Msg: "session registry cache warm-up", Outcome: "resumed", From: 21001, Entries: 0}},
			"known":     {{Time: tFailoverWarm.Format(time.RFC3339Nano), Msg: "known session store cache warm-up", Outcome: "resumed", From: 20001, Entries: 0}},
		},
		outageReads: map[string][]resumeLogRecord{
			"interests": {{Time: tOutageWarm.Format(time.RFC3339Nano), Msg: "interest registry cache warm-up", Outcome: "resumed", From: 21001, Entries: 2, Markers: 1}},
			"roles":     {{Time: tOutageWarm.Format(time.RFC3339Nano), Msg: "role claims cache warm-up", Outcome: "resumed", From: 1001, Entries: 1, Markers: 1}},
			"sessions":  {{Time: tOutageWarm.Format(time.RFC3339Nano), Msg: "session registry cache warm-up", Outcome: "resumed", From: 21001, Entries: 2, Markers: 1}},
			"known":     {{Time: tOutageWarm.Format(time.RFC3339Nano), Msg: "known session store cache warm-up", Outcome: "resumed", From: 20001, Entries: 0}},
		},
		gapReads: map[string][]resumeLogRecord{
			"interests": {{Time: tGapWarm.Format(time.RFC3339Nano), Msg: "interest registry cache warm-up", Outcome: "resumed", From: 21004, Entries: 0}},
			"roles":     {{Time: tGapWarm.Format(time.RFC3339Nano), Msg: "role claims cache warm-up", Outcome: "resumed", From: 1003, Entries: 0}},
			"sessions":  {{Time: tGapWarm.Format(time.RFC3339Nano), Msg: "session registry cache warm-up", Outcome: "completed", Entries: 1}},
			"known":     {{Time: tGapWarm.Format(time.RFC3339Nano), Msg: "known session store cache warm-up", Outcome: "resumed", From: 20001, Entries: 0}},
		},
	}
	if mutate != nil {
		mutate(fix)
	}

	mustWrite := func(name string, v any) {
		t.Helper()
		if err := writeJSON(filepath.Join(dir, name), v); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite("trial.json", map[string]any{"seeded": tSeeded.UnixNano()})
	// seed-state.json names only sessions, interests, and known, matching live_resume.
	mustWrite("seed-state.json", map[string]streamEvidence{
		"sessions":  makeStreamEvidence(tSeeded, 20000, 1, 20000, 3, "rg-sessions"),
		"interests": makeStreamEvidence(tSeeded, 20000, 1, 20000, 3, "rg-interests"),
		"known":     makeStreamEvidence(tSeeded, 20000, 1, 20000, 3, "rg-known"),
	})

	claims := make([]claimEvidence, 1000)
	for i := range 1000 {
		claims[i] = claimEvidence{
			Session: sessionID("base", i),
			Claim: roleMessage{
				Key:      fmt.Sprintf("refill-base-%d", i),
				Sequence: uint64(i + 1),
				Claim:    store.RoleClaim{HolderSessionID: sessionID("base", i)},
			},
		}
	}
	mustWrite("claims.json", claims)

	beforeFailover := map[string]streamEvidence{
		"sessions":  makeStreamEvidence(tConnFailover, 20000, 1, 21000, 3, "rg-sessions"),
		"interests": makeStreamEvidence(tConnFailover, 20000, 1, 21000, 3, "rg-interests"),
		"known":     makeStreamEvidence(tConnFailover, 20000, 1, 20000, 3, "rg-known"),
		"roles":     makeStreamEvidence(tConnFailover, 1000, 1, 1000, 3, "rg-roles"),
	}
	mustWrite("before-failover.json", beforeFailover)
	afterFailover := map[string]streamEvidence{
		"sessions":  makeStreamEvidence(tConnReconnected, 20000, 1, 21000, 3, "rg-sessions"),
		"interests": makeStreamEvidence(tConnReconnected, 20000, 1, 21000, 3, "rg-interests"),
		"known":     makeStreamEvidence(tConnReconnected, 20000, 1, 20000, 3, "rg-known"),
		"roles":     makeStreamEvidence(tConnReconnected, 1000, 1, 1000, 3, "rg-roles"),
	}
	mustWrite("after-failover.json", afterFailover)

	outageAfter := map[string]streamEvidence{
		"sessions":  makeStreamEvidence(tOutageEnd, 20001, 1, 21003, 3, "rg-sessions"),
		"interests": makeStreamEvidence(tOutageEnd, 20001, 1, 21003, 3, "rg-interests"),
		"known":     makeStreamEvidence(tOutageEnd, 20000, 1, 20000, 3, "rg-known"),
		"roles":     makeStreamEvidence(tOutageEnd, 1001, 1, 1002, 3, "rg-roles"),
	}
	mustWrite("outage.json", changeEvidence{
		Started: tOutageStart.UnixNano(),
		Before:  afterFailover,
		Writes: []writeEvidence{
			{Bucket: "sessions", Key: "put-0", Revision: 21001, Operation: "PUT"},
			{Bucket: "sessions", Key: "base-19998", Revision: 21002, Operation: "PUT"},
			{Bucket: "sessions", Key: "base-19999", Revision: 21003, Operation: "DEL"},
			{Bucket: "interests", Key: "put-0", Revision: 21001, Operation: "PUT"},
			{Bucket: "interests", Key: "base-19998", Revision: 21002, Operation: "PUT"},
			{Bucket: "interests", Key: "base-19999", Revision: 21003, Operation: "DEL"},
			{Bucket: "roles", Key: "refill-new", Revision: 1001, Operation: "PUT"},
			{Bucket: "roles", Key: "refill-base-4", Revision: 1002, Operation: "DEL"},
		},
		After: outageAfter,
		Ended: tOutageEnd.UnixNano(),
	})

	gapAfter := map[string]streamEvidence{
		"sessions":  makeStreamEvidence(tGapEnd, 1, 21005, 21005, 3, "rg-sessions"),
		"interests": makeStreamEvidence(tGapEnd, 20001, 1, 21003, 3, "rg-interests"),
		"known":     makeStreamEvidence(tGapEnd, 20000, 1, 20000, 3, "rg-known"),
		"roles":     makeStreamEvidence(tGapEnd, 1001, 1, 1002, 3, "rg-roles"),
	}
	mustWrite("gap.json", changeEvidence{
		Started: tGapStart.UnixNano(),
		Before:  outageAfter,
		Writes: []writeEvidence{
			{Bucket: "sessions", Key: "gap-0", Revision: 21004, Operation: "PUT"},
			{Bucket: "sessions", Key: "gap-1", Revision: 21005, Operation: "PUT"},
		},
		After: gapAfter,
		Floor: 21005,
		Ended: tGapEnd.UnixNano(),
	})

	events := []string{
		fmt.Sprintf("%d\tconnected\tfailover\t%d\t1", tConnFailover.UnixNano(), pid),
		fmt.Sprintf("%d\tfailover\tresume\t%d\t1", tFailover.UnixNano(), pid),
		fmt.Sprintf("%d\tconnected\treconnected\t%d\t2", tConnReconnected.UnixNano(), pid),
		fmt.Sprintf("%d\tpause\toutage\t%d\t-", tOutagePause.UnixNano(), pid),
		fmt.Sprintf("%d\tdisconnected\toutage\t%d\trefill-resume", tOutageDisc.UnixNano(), pid),
		fmt.Sprintf("%d\tcontinue\toutage\t%d\t-", tOutageCont.UnixNano(), pid),
		fmt.Sprintf("%d\tpause\tgap\t%d\t-", tGapPause.UnixNano(), pid),
		fmt.Sprintf("%d\tdisconnected\tgap\t%d\trefill-resume", tGapDisc.UnixNano(), pid),
		fmt.Sprintf("%d\tcontinue\tgap\t%d\t-", tGapCont.UnixNano(), pid),
	}
	if err := os.WriteFile(filepath.Join(dir, "process.tsv"), []byte(strings.Join(events, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	writeConnz := func(phase string, member int, at time.Time, names ...string) {
		conns := make([]map[string]string, 0, len(names))
		for _, n := range names {
			conns = append(conns, map[string]string{"name": n})
		}
		mustWrite(fmt.Sprintf("connections-%s-%d.json", phase, member), map[string]any{
			"now":         at,
			"connections": conns,
		})
	}
	writeConnz("failover", 0, tConnFailover.Add(-100*time.Millisecond), fix.connName)
	writeConnz("failover", 1, tConnFailover.Add(-100*time.Millisecond))
	writeConnz("failover", 2, tConnFailover.Add(-100*time.Millisecond))
	writeConnz("reconnected", 1, tConnReconnected.Add(-100*time.Millisecond), fix.connName)
	writeConnz("reconnected", 2, tConnReconnected.Add(-100*time.Millisecond))
	writeConnz("outage", 1, tOutageDisc.Add(-100*time.Millisecond))
	writeConnz("outage", 2, tOutageDisc.Add(-100*time.Millisecond))
	writeConnz("gap", 1, tGapDisc.Add(-100*time.Millisecond))
	writeConnz("gap", 2, tGapDisc.Add(-100*time.Millisecond))

	for name, state := range map[string]string{
		"listener.proc-start":       "S",
		"outage-pause.proc-stat":    "T",
		"outage-continue.proc-stat": "S",
		"gap-pause.proc-stat":       "T",
		"gap-continue.proc-stat":    "S",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(makeProcStat(pid, state, 998877)), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	beforeRoles := make(map[string][]string, 1000)
	afterRoles := make(map[string][]string, 1000)
	for i := range 1000 {
		sid := sessionID("base", i)
		role := fmt.Sprintf("refill-base-%d", i)
		beforeRoles[sid] = []string{role}
		if i != 4 {
			afterRoles[sid] = []string{role}
		}
	}
	afterRoles[sessionID("base", 1000)] = []string{"refill-new"}

	writeSurface := func(name string, frame surfaceFrame) {
		data, err := json.Marshal(frame)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), append(data, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeSurface("before-surface.jsonl", surfaceFrame{
		Sessions: observation{
			List: "sessions", Start: tBeforeSurface.UnixNano(), End: tBeforeSurface.UnixNano(),
			Status: http.StatusOK, Rows: 20000,
			Sets:  map[string]string{"base": "1:20000", "put": ".:1", "gap": ".:2"},
			Roles: beforeRoles,
		},
		Interests: observation{
			List: "interests", Start: tBeforeSurface.UnixNano(), End: tBeforeSurface.UnixNano(),
			Status: http.StatusOK, Rows: 20000,
			Sets: map[string]string{"base": "1:20000", "put": ".:1", "gap": ".:2"},
		},
	})
	writeSurface("outage-surface.jsonl", surfaceFrame{
		Sessions: observation{
			List: "sessions", Start: tOutageSurface.UnixNano(), End: tOutageSurface.UnixNano(),
			Status: http.StatusOK, Rows: 20000,
			Sets:  map[string]string{"base": "1:19998,2:1,.:1", "put": "1:1", "gap": ".:2"},
			Roles: afterRoles,
		},
		Interests: observation{
			List: "interests", Start: tOutageSurface.UnixNano(), End: tOutageSurface.UnixNano(),
			Status: http.StatusOK, Rows: 20000,
			Sets: map[string]string{"base": "1:19998,2:1,.:1", "put": "1:1", "gap": ".:2"},
		},
	})
	writeSurface("gap-surface.jsonl", surfaceFrame{
		Sessions: observation{
			List: "sessions", Start: tGapSurface.UnixNano(), End: tGapSurface.UnixNano(),
			Status: http.StatusOK, Rows: 1,
			Sets: map[string]string{"base": ".:20000", "put": ".:1", "gap": ".:1,1:1"},
		},
		Interests: observation{
			List: "interests", Start: tGapSurface.UnixNano(), End: tGapSurface.UnixNano(),
			Status: http.StatusOK, Rows: 20000,
			Sets: map[string]string{"base": "1:19998,2:1,.:1", "put": "1:1", "gap": ".:2"},
		},
	})

	var logLines []string
	appendJSON := func(rec resumeLogRecord) {
		data, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		logLines = append(logLines, string(data))
	}
	for _, rec := range []resumeLogRecord{
		{Time: tInitWarm.Format(time.RFC3339Nano), Msg: "interest registry cache warm-up", Outcome: "completed", Entries: 20000},
		{Time: tInitWarm.Format(time.RFC3339Nano), Msg: "role claims cache warm-up", Outcome: "completed", Entries: 0},
		{Time: tInitWarm.Format(time.RFC3339Nano), Msg: "session registry cache warm-up", Outcome: "completed", Entries: 20000},
		{Time: tInitWarm.Format(time.RFC3339Nano), Msg: "known session store cache warm-up", Outcome: "completed", Entries: 20000},
	} {
		appendJSON(rec)
	}
	logLines = append(logLines, fmt.Sprintf(`%s INFO envoy nats reconnected name=%q server="2 of 3"`, tReconnect.Format("2006/01/02 15:04:05"), fix.connName))
	for _, kind := range []string{"interests", "roles", "sessions", "known"} {
		for _, rec := range fix.failoverReads[kind] {
			appendJSON(rec)
		}
		for _, rec := range fix.outageReads[kind] {
			appendJSON(rec)
		}
	}
	appendJSON(resumeLogRecord{
		Time:    tGapWarm.Add(-100 * time.Millisecond).Format(time.RFC3339Nano),
		Msg:     "session registry rewatch reads its bucket whole: messages past the resume point were removed",
		Cause:   "messages past the resume point were removed",
		First:   21005,
		Through: 21003,
	})
	for _, kind := range []string{"interests", "roles", "sessions", "known"} {
		for _, rec := range fix.gapReads[kind] {
			appendJSON(rec)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "listener.log"), []byte(strings.Join(logLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestJudgeResume(t *testing.T) {
	t.Run("real evidence shape passes", func(t *testing.T) {
		dir := writeResumeEvidence(t, nil)
		v, err := judgeResume([]string{"-dir", dir})
		if err != nil {
			t.Fatal(err)
		}
		if len(v.problems) != 0 || v.invalid != "" {
			t.Fatalf("got problems=%v invalid=%q, want PASS", v.problems, v.invalid)
		}
	})
	t.Run("stamped build real evidence shape passes", func(t *testing.T) {
		dir := writeResumeEvidence(t, func(f *resumeFixture) {
			f.connName = "envoy-listener refill-resume legion@7dfe5ab29021770e555774bbe15fb771f4adca89"
		})
		v, err := judgeResume([]string{"-dir", dir})
		if err != nil {
			t.Fatal(err)
		}
		if len(v.problems) != 0 || v.invalid != "" {
			t.Fatalf("got problems=%v invalid=%q, want PASS", v.problems, v.invalid)
		}
	})

	for _, row := range []struct {
		name, kind string
		from       uint64
		entries    int
	}{
		{"sessions from 20001 in failover is FAIL", "sessions", 20001, 1000},
		{"interests from 20001 in failover is FAIL", "interests", 20001, 1000},
		{"known replays a seeded record in failover is FAIL", "known", 20000, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := writeResumeEvidence(t, func(f *resumeFixture) {
				f.failoverReads[row.kind][0].From = row.from
				f.failoverReads[row.kind][0].Entries = row.entries
			})
			v, err := judgeResume([]string{"-dir", dir})
			if err != nil {
				t.Fatal(err)
			}
			if len(v.problems) != 1 || !strings.Contains(v.problems[0], "member failover: "+liveWatchers[row.kind]+" from_revision") {
				t.Fatalf("got problems=%v invalid=%q, want FAIL for replay before the observed pre-failover last+1", v.problems, v.invalid)
			}
		})
	}

	t.Run("role watcher resuming from revision 1 in failover is FAIL", func(t *testing.T) {
		dir := writeResumeEvidence(t, func(f *resumeFixture) {
			f.failoverReads["roles"][0].From = 1
			f.failoverReads["roles"][0].Entries = 1000
		})
		v, err := judgeResume([]string{"-dir", dir})
		if err != nil {
			t.Fatal(err)
		}
		if len(v.problems) == 0 {
			t.Fatalf("got problems=%v invalid=%q, want FAIL for role replay from revision 1", v.problems, v.invalid)
		}
	})

	t.Run("role watcher resuming from revision 1 in outage is FAIL", func(t *testing.T) {
		dir := writeResumeEvidence(t, func(f *resumeFixture) {
			f.outageReads["roles"][0].From = 1
			f.outageReads["roles"][0].Entries = 1001
			f.outageReads["roles"][0].Markers = 1
		})
		v, err := judgeResume([]string{"-dir", dir})
		if err != nil {
			t.Fatal(err)
		}
		if len(v.problems) == 0 {
			t.Fatalf("got problems=%v invalid=%q, want FAIL for role replay from revision 1 in outage", v.problems, v.invalid)
		}
	})

	t.Run("session watcher resuming from 20001 instead of observed last plus one is FAIL", func(t *testing.T) {
		dir := writeResumeEvidence(t, func(f *resumeFixture) {
			f.outageReads["sessions"][0].From = 20001
			f.outageReads["sessions"][0].Entries = 1002
			f.outageReads["sessions"][0].Markers = 1
		})
		v, err := judgeResume([]string{"-dir", dir})
		if err != nil {
			t.Fatal(err)
		}
		if len(v.problems) == 0 {
			t.Fatalf("got problems=%v invalid=%q, want FAIL for session resuming from 20001", v.problems, v.invalid)
		}
	})

	t.Run("interest watcher resuming from 20001 in gap is FAIL", func(t *testing.T) {
		dir := writeResumeEvidence(t, func(f *resumeFixture) {
			f.gapReads["interests"][0].From = 20001
			f.gapReads["interests"][0].Entries = 1003
		})
		v, err := judgeResume([]string{"-dir", dir})
		if err != nil {
			t.Fatal(err)
		}
		if len(v.problems) == 0 {
			t.Fatalf("got problems=%v invalid=%q, want FAIL for interest resuming from 20001 in gap", v.problems, v.invalid)
		}
	})

	t.Run("FAIL in an earlier bucket is not turned into INVALID by a later bucket", func(t *testing.T) {
		dir := writeResumeEvidence(t, func(f *resumeFixture) {
			f.outageReads["interests"][0].Outcome = "completed"
			f.outageReads["known"] = nil
		})
		for range 20 {
			v, err := judgeResume([]string{"-dir", dir})
			if err != nil {
				t.Fatal(err)
			}
			if len(v.problems) == 0 {
				t.Fatalf("got problems=%v invalid=%q, want FAIL preserved over later bucket INVALID", v.problems, v.invalid)
			}
		}
	})

	t.Run("INVALID in an earlier bucket does not hide FAIL in a later bucket", func(t *testing.T) {
		dir := writeResumeEvidence(t, func(f *resumeFixture) {
			f.outageReads["interests"] = nil
			f.outageReads["known"][0].Outcome = "completed"
		})
		for range 20 {
			v, err := judgeResume([]string{"-dir", dir})
			if err != nil {
				t.Fatal(err)
			}
			if len(v.problems) == 0 {
				t.Fatalf("got problems=%v invalid=%q, want FAIL preserved over earlier bucket INVALID", v.problems, v.invalid)
			}
		}
	})

	t.Run("INVALID verdict is deterministic across repeated runs", func(t *testing.T) {
		dir := writeResumeEvidence(t, func(f *resumeFixture) {
			f.outageReads["interests"] = nil
			f.outageReads["known"] = nil
		})
		var first string
		for i := range 20 {
			v, err := judgeResume([]string{"-dir", dir})
			if err != nil {
				t.Fatal(err)
			}
			if len(v.problems) != 0 || v.invalid == "" {
				t.Fatalf("run %d: got problems=%v invalid=%q, want INVALID", i, v.problems, v.invalid)
			}
			if i == 0 {
				first = v.invalid
			} else if v.invalid != first {
				t.Fatalf("run %d: invalid = %q, want deterministic %q", i, v.invalid, first)
			}
		}
	})
}
