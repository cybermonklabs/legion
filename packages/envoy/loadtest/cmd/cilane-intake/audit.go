package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
)

// streamMsg is one message of the CI stream as the audit reads it: its sequence, its subject's
// kind, its delivery id (its message id, which bus.Client.PublishCI sets to the delivery GUID) and,
// for a check run, the run's id.
type streamMsg struct {
	seq        uint64
	kind, id   string
	checkRunID int64
}

// parkedRow is one ci_event_parked row.
type parkedRow struct {
	epoch          int64
	seq            uint64
	kind, delivery string
	reason         string
}

// auditKind is one kind's verdict: of its messages, those claimed under the kind's effect and not
// parked (applied), those parked and not claimed (by reason), those both, those neither, and those
// whose parked row at their (epoch, sequence) names another delivery or kind.
type auditKind struct {
	Messages       int            `json:"messages"`
	Effect         string         `json:"effect,omitempty"`
	Applied        int            `json:"applied"`
	Parked         map[string]int `json:"parked"`
	Both           int            `json:"applied_and_parked"`
	Missing        int            `json:"missing"`
	ParkedMismatch int            `json:"parked_mismatch"`
	Verdict        string         `json:"verdict"`
}

// auditReport is audit's JSON (-out).
type auditReport struct {
	Epoch                 int64                 `json:"stream_epoch"`
	FirstSeq              uint64                `json:"stream_first_seq"`
	LastSeq               uint64                `json:"stream_last_seq"`
	Read                  int                   `json:"read"`
	ByKind                map[string]*auditKind `json:"by_kind"`
	IDsStoredMoreThanOnce int                   `json:"ids_stored_more_than_once"`
	ParkedNotOnStream     int                   `json:"parked_not_on_stream"`
	ClaimsNotOnStream     map[string]int        `json:"claims_not_on_stream"`
	CheckRunIDsOnStream   int                   `json:"check_run_ids_on_stream"`
	CheckRunRows          int                   `json:"check_run_rows"`
	CheckRunsWithoutRow   int                   `json:"check_runs_without_row"`
	CheckRunRowsNotOnLane int                   `json:"check_run_rows_not_on_stream"`
	Positions             []string              `json:"positions"`
	Gaps                  int                   `json:"gaps"`
	Faults                []string              `json:"faults"`
	Verdict               string                `json:"verdict"`
}

// parseEffects reads -effects, kind=effect,...
func parseEffects(value string) (map[string]string, error) {
	out := map[string]string{}
	for _, pair := range strings.Split(value, ",") {
		if pair == "" {
			continue
		}
		kind, effect, ok := strings.Cut(pair, "=")
		if !ok || kind == "" || effect == "" {
			return nil, fmt.Errorf("-effects: %q is no kind=effect", pair)
		}
		out[kind] = effect
	}
	return out, nil
}

// judge classifies every message of msgs, read from the stream of epoch, against claims (effect ->
// delivery ids) and parked: each must be applied (claimed under its kind's effect) or parked, once,
// and no parked row or claim of an effect may name what the stream does not hold. checkRuns are
// ci_check_runs' ids: each check run on the stream must have one, and none may be missing from it.
func judge(epoch int64, msgs []streamMsg, effects map[string]string, claims map[string]map[string]bool, parked []parkedRow, checkRuns []int64) auditReport {
	r := auditReport{Epoch: epoch, Read: len(msgs), ByKind: map[string]*auditKind{}, ClaimsNotOnStream: map[string]int{}, Faults: []string{}}
	fault := func(format string, args ...any) {
		if len(r.Faults) < 40 {
			r.Faults = append(r.Faults, fmt.Sprintf(format, args...))
		}
	}
	type key struct {
		epoch int64
		seq   uint64
	}
	parkedAt := make(map[key]parkedRow, len(parked))
	for _, p := range parked {
		parkedAt[key{p.epoch, p.seq}] = p
	}
	onStream := make(map[key]bool, len(msgs))
	ids := make(map[string]int, len(msgs))
	runIDs := map[int64]bool{}
	for _, m := range msgs {
		onStream[key{epoch, m.seq}] = true
		ids[m.id]++
		k := r.ByKind[m.kind]
		if k == nil {
			k = &auditKind{Effect: effects[m.kind], Parked: map[string]int{}}
			r.ByKind[m.kind] = k
		}
		k.Messages++
		if m.kind == contracts.GithubCheckRun && m.checkRunID != 0 {
			runIDs[m.checkRunID] = true
		}
		claimed := k.Effect != "" && claims[k.Effect][m.id]
		p, isParked := parkedAt[key{epoch, m.seq}]
		if isParked && (p.delivery != m.id || p.kind != m.kind) {
			k.ParkedMismatch++
			fault("seq %d: parked as %s %s, the stream holds %s %s", m.seq, p.kind, p.delivery, m.kind, m.id)
		}
		switch {
		case claimed && isParked:
			k.Both++
			fault("seq %d %s %s: applied (%s) and parked (%s)", m.seq, m.kind, m.id, k.Effect, p.reason)
		case claimed:
			k.Applied++
		case isParked:
			k.Parked[p.reason]++
		default:
			k.Missing++
			fault("seq %d %s %s: neither applied nor parked", m.seq, m.kind, m.id)
		}
	}
	for id, n := range ids {
		if n > 1 {
			r.IDsStoredMoreThanOnce++
			fault("delivery %s is on the stream %d times", id, n)
		}
	}
	for _, p := range parked {
		if !onStream[key{p.epoch, p.seq}] {
			r.ParkedNotOnStream++
			fault("parked (%d, %d) %s %s is not a message of the stream read", p.epoch, p.seq, p.kind, p.delivery)
		}
	}
	for _, effect := range slices.Sorted(maps.Keys(claims)) {
		r.ClaimsNotOnStream[effect] += 0
		for id := range claims[effect] {
			if ids[id] == 0 {
				r.ClaimsNotOnStream[effect]++
				fault("claim (%s, %s) names no delivery on the stream", id, effect)
			}
		}
	}
	rows := make(map[int64]bool, len(checkRuns))
	for _, id := range checkRuns {
		rows[id] = true
		if !runIDs[id] {
			r.CheckRunRowsNotOnLane++
		}
	}
	r.CheckRunIDsOnStream, r.CheckRunRows = len(runIDs), len(checkRuns)
	for id := range runIDs {
		if !rows[id] {
			r.CheckRunsWithoutRow++
			fault("check run %d is on the stream and has no ci_check_runs row", id)
		}
	}
	r.Verdict = "PASS"
	for _, kind := range slices.Sorted(maps.Keys(r.ByKind)) {
		k := r.ByKind[kind]
		switch {
		case k.Messages == 0:
			k.Verdict = "UNKNOWN"
		case k.Missing > 0 || k.Both > 0 || k.ParkedMismatch > 0:
			k.Verdict = "FAIL"
		default:
			k.Verdict = "PASS"
		}
		if k.Verdict == "FAIL" {
			r.Verdict = "FAIL"
		}
	}
	claimsAway := 0
	for _, n := range r.ClaimsNotOnStream {
		claimsAway += n
	}
	if r.IDsStoredMoreThanOnce > 0 || r.ParkedNotOnStream > 0 || claimsAway > 0 || r.CheckRunsWithoutRow > 0 || r.CheckRunRowsNotOnLane > 0 {
		r.Verdict = "FAIL"
	}
	// An audit that read no message judged nothing.
	if len(msgs) == 0 && r.Verdict == "PASS" {
		r.Verdict = "UNKNOWN"
		fault("the audit read no message of the stream")
	}
	return r
}

// checkRunID is the id of the check run a check_run envelope's payload carries: the body's
// check_run.id, or a marker's object_id.
func checkRunID(data []byte) (string, int64, error) {
	var item contracts.Envelope
	if err := json.Unmarshal(data, &item); err != nil {
		return "", 0, err
	}
	var body struct {
		CheckRun struct {
			ID int64 `json:"id"`
		} `json:"check_run"`
		ObjectID string `json:"object_id"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &body); err != nil {
		return item.SourceEventID, 0, err
	}
	if body.CheckRun.ID != 0 {
		return item.SourceEventID, body.CheckRun.ID, nil
	}
	id, err := strconv.ParseInt(body.ObjectID, 10, 64)
	return item.SourceEventID, id, err
}

// audit reads every message of the CI stream as the admin user and Dispatch's claims, parked rows,
// check runs, positions and gaps, judges each message applied or parked once (judge), and writes
// auditReport to -out. It exits 1 on a FAIL or UNKNOWN verdict.
func audit(args []string) error {
	fs := flag.NewFlagSet("audit", flag.ExitOnError)
	dir := fs.String("dir", "", "cilanehub setup's directory")
	database := fs.String("database", "", "Dispatch's database")
	outPath := fs.String("out", "", "the report file")
	effectsFlag := fs.String("effects", "check_run=ci_check_run,workflow_job=ci_job_ack", "the claim each applied kind's messages make, kind=effect,...")
	_ = fs.Parse(args)
	if *database == "" || *outPath == "" {
		return errors.New("-database and -out are required")
	}
	effects, err := parseEffects(*effectsFlag)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
	conn, err := adminConn(*dir, "cilane-intake-audit")
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		return err
	}
	stream, err := js.Stream(ctx, ciStream)
	if err != nil {
		return err
	}
	info, err := stream.Info(ctx)
	if err != nil {
		return err
	}
	epoch := info.Created.UnixMicro()
	msgs := make([]streamMsg, 0, info.State.Msgs)
	if info.State.Msgs > 0 {
		consumer, err := stream.OrderedConsumer(ctx, jetstream.OrderedConsumerConfig{DeliverPolicy: jetstream.DeliverAllPolicy})
		if err != nil {
			return err
		}
		iter, err := consumer.Messages()
		if err != nil {
			return err
		}
		for {
			msg, err := iter.Next()
			if err != nil {
				iter.Stop()
				return fmt.Errorf("read %s after %d messages: %w", ciStream, len(msgs), err)
			}
			meta, err := msg.Metadata()
			if err != nil {
				iter.Stop()
				return err
			}
			m := streamMsg{seq: meta.Sequence.Stream, kind: kindOf(msg.Subject()), id: msg.Headers().Get(natsgo.MsgIdHdr)}
			if m.kind == contracts.GithubCheckRun || m.id == "" {
				source, run, err := checkRunID(msg.Data())
				if m.id == "" {
					m.id = source
				}
				if m.kind == contracts.GithubCheckRun && err == nil {
					m.checkRunID = run
				}
			}
			msgs = append(msgs, m)
			if meta.Sequence.Stream >= info.State.LastSeq {
				break
			}
		}
		iter.Stop()
	}
	db, err := pgx.Connect(ctx, *database)
	if err != nil {
		return err
	}
	defer db.Close(context.Background())
	claims := map[string]map[string]bool{}
	for _, effect := range effects {
		claims[effect] = map[string]bool{}
	}
	rows, err := db.Query(ctx, `select delivery_id, effect from applied_deliveries where effect = any($1)`, slices.Collect(maps.Values(effects)))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, effect string
		if err := rows.Scan(&id, &effect); err != nil {
			return err
		}
		claims[effect][id] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var parked []parkedRow
	rows, err = db.Query(ctx, `select stream_epoch, stream_seq, kind, delivery, reason from ci_event_parked`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var p parkedRow
		var seq int64
		if err := rows.Scan(&p.epoch, &seq, &p.kind, &p.delivery, &p.reason); err != nil {
			return err
		}
		p.seq = uint64(seq)
		parked = append(parked, p)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var checkRuns []int64
	rows, err = db.Query(ctx, `select check_run_id from ci_check_runs`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		checkRuns = append(checkRuns, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	report := judge(epoch, msgs, effects, claims, parked, checkRuns)
	report.FirstSeq, report.LastSeq = info.State.FirstSeq, info.State.LastSeq
	rows, err = db.Query(ctx, `select format('%s/%s last_applied_seq=%s fetched_seq=%s stream_epoch=%s last_applied_published_at=%s last_commit_at=%s',
			durable, worker, last_applied_seq, fetched_seq, stream_epoch, last_applied_published_at, last_commit_at)
		from ci_event_positions order by durable, worker`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return err
		}
		report.Positions = append(report.Positions, line)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := db.QueryRow(ctx, `select count(*) from ci_event_gaps`).Scan(&report.Gaps); err != nil {
		return err
	}
	b, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(*outPath, b, 0o644); err != nil {
		return err
	}
	for _, kind := range slices.Sorted(maps.Keys(report.ByKind)) {
		k := report.ByKind[kind]
		fmt.Printf("audit: %s: %s messages=%d effect=%s applied=%d parked=%v both=%d missing=%d parked_mismatch=%d\n",
			kind, k.Verdict, k.Messages, k.Effect, k.Applied, k.Parked, k.Both, k.Missing, k.ParkedMismatch)
	}
	fmt.Printf("audit: %s epoch=%d read=%d seq=%d-%d ids_stored_more_than_once=%d parked_not_on_stream=%d claims_not_on_stream=%v check_runs on_stream=%d rows=%d without_row=%d rows_not_on_stream=%d gaps=%d positions=%q\n",
		report.Verdict, report.Epoch, report.Read, report.FirstSeq, report.LastSeq, report.IDsStoredMoreThanOnce, report.ParkedNotOnStream,
		report.ClaimsNotOnStream, report.CheckRunIDsOnStream, report.CheckRunRows, report.CheckRunsWithoutRow, report.CheckRunRowsNotOnLane, report.Gaps, report.Positions)
	for _, f := range report.Faults {
		fmt.Println("audit: fault:", f)
	}
	if report.Verdict != "PASS" {
		return fmt.Errorf("audit: %s", report.Verdict)
	}
	return nil
}
