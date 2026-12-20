package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	"github.com/jackc/pgx/v5"
)

// ciKinds are the events whose copies dispatch-ci reads, each with the effect Dispatch's build
// claims for one in applied_deliveries (internal/dispatch/cievents: runs.go, suites.go,
// workflow_runs.go, jobs_ack.go), or "" for a kind it has no handler for, which it parks with
// reason no_handler.
var ciKinds = map[string]string{
	"check_run":    "ci_check_run",
	"workflow_job": "ci_job_ack",
	"workflow_run": "ci_workflow_run",
	"check_suite":  "ci_check_suite",
	"status":       "",
}

// parkedRow is a ci_event_parked row of one delivery.
type parkedRow struct {
	Kind, Reason string
	Seq          uint64
	Epoch        int64
}

// dbFacts is what Dispatch's record holds for one delivery GUID: its claims of CI effects in
// applied_deliveries (an effect named ci_...), its ci_event_parked rows and its ci_event_held rows.
type dbFacts struct {
	Effects map[string]int
	Parked  []parkedRow
	Held    int
}

// judge compares each CI delivery of sent with its copies and the record, and answers one line
// for each mismatch; none means every delivery matched. A delivery answered 2xx must have exactly
// one copy on the stream, a copy whose kind is its event and whose payload is the body sent, and
// exactly one outcome: for check_run one ci_check_run claim and the run's ci_check_runs row
// (runs, by check-run id), for check_suite, workflow_run and workflow_job one claim of the kind's
// effect, and for the other kinds one ci_event_parked row with reason no_handler at the copy's
// stream epoch and sequence; no other CI
// claim, no other parked row and no held row. A delivery not answered 2xx is a mismatch itself,
// and so is any copy or row of it. No CI delivery, or no copy at all, is a mismatch: an empty
// reading is never a pass.
func judge(sent []sentLine, copies []copyLine, facts map[string]dbFacts, runs map[int64]bool) []string {
	var problems []string
	byGUID := map[string]sentLine{}
	var order []string
	for _, s := range sent {
		if _, ok := ciKinds[s.Event]; !ok {
			continue
		}
		if s.GUID == "" {
			problems = append(problems, fmt.Sprintf("a %s send names no GUID", s.Event))
			continue
		}
		if _, seen := byGUID[s.GUID]; seen {
			problems = append(problems, fmt.Sprintf("delivery %s (%s): sent twice under one GUID", s.GUID, s.Event))
			continue
		}
		byGUID[s.GUID] = s
		order = append(order, s.GUID)
	}
	if len(byGUID) == 0 {
		problems = append(problems, "UNKNOWN: the sent file holds no CI delivery, so nothing was judged")
	}
	if len(copies) == 0 {
		problems = append(problems, "UNKNOWN: the copies file holds no CI copy, so no copy was seen")
	}
	stored := map[string]map[uint64]copyLine{}
	for _, c := range copies {
		if _, ok := byGUID[c.GUID]; !ok {
			continue
		}
		if stored[c.GUID] == nil {
			stored[c.GUID] = map[uint64]copyLine{}
		}
		stored[c.GUID][c.Sequence] = c
	}
	for _, id := range order {
		s, f := byGUID[id], facts[id]
		prefix := fmt.Sprintf("delivery %s (%s):", id, s.Event)
		if s.Status < 200 || s.Status >= 300 || s.Error != "" {
			reason := ""
			if s.Error != "" {
				reason = ": " + s.Error
			}
			problems = append(problems, fmt.Sprintf("%s answered status %d, not 2xx%s", prefix, s.Status, reason))
			if len(stored[id]) > 0 || len(f.Effects) > 0 || len(f.Parked) > 0 || f.Held > 0 {
				problems = append(problems, fmt.Sprintf("%s not answered 2xx, yet has %d copies, claims %v, %d parked and %d held rows", prefix, len(stored[id]), f.Effects, len(f.Parked), f.Held))
			}
			continue
		}
		if len(stored[id]) != 1 {
			problems = append(problems, fmt.Sprintf("%s %d copies on the stream, want 1", prefix, len(stored[id])))
		}
		var c copyLine
		for _, seq := range slices.Sorted(maps.Keys(stored[id])) {
			c = stored[id][seq]
			switch {
			case c.Invalid != "":
				problems = append(problems, fmt.Sprintf("%s the copy at sequence %d: %s", prefix, seq, c.Invalid))
			case c.Kind != s.Event:
				problems = append(problems, fmt.Sprintf("%s the copy at sequence %d is under kind %s", prefix, seq, c.Kind))
			case c.SHA256 != s.SHA256:
				problems = append(problems, fmt.Sprintf("%s the copy at sequence %d holds a payload other than the body sent", prefix, seq))
			}
		}
		effect := ciKinds[s.Event]
		for name, n := range f.Effects {
			if name != effect || n != 1 {
				problems = append(problems, fmt.Sprintf("%s %d claims of effect %s", prefix, n, name))
			}
		}
		if f.Held > 0 {
			problems = append(problems, fmt.Sprintf("%s %d held claims never settled", prefix, f.Held))
		}
		if effect != "" {
			if f.Effects[effect] == 0 {
				problems = append(problems, fmt.Sprintf("%s no %s claim", prefix, effect))
			}
			if len(f.Parked) > 0 {
				problems = append(problems, fmt.Sprintf("%s applied and also parked: %+v", prefix, f.Parked))
			}
			if s.Event == "check_run" && len(stored[id]) > 0 && !runs[c.RunID] {
				problems = append(problems, fmt.Sprintf("%s no ci_check_runs row for check run %d", prefix, c.RunID))
			}
			continue
		}
		want := parkedRow{Kind: s.Event, Reason: "no_handler", Seq: c.Sequence, Epoch: c.Epoch}
		if len(f.Parked) != 1 || f.Parked[0] != want {
			problems = append(problems, fmt.Sprintf("%s parked rows %+v, want one %+v", prefix, f.Parked, want))
		}
	}
	return problems
}

// verifyCmd judges a run's CI deliveries against the copies observe saw and Dispatch's record:
//
//	ci-webhook-replay verify -sent <sent.jsonl> -copies <copies.jsonl> -database <url>
//
// It reads the record by each delivery's GUID, the source_event_id Dispatch claims and parks a
// copy under, in one repeatable-read, read-only transaction, so every table is read at one moment.
// It prints a MISMATCH line for each mismatch judge finds, then a summary line, and fails when
// there is any mismatch or a read fails.
func verifyCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	sentPath := fs.String("sent", "", "the sent.jsonl the replay wrote")
	copiesPath := fs.String("copies", "", "the copies.jsonl observe wrote")
	database := fs.String("database", "", "Dispatch's PostgreSQL URL")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *sentPath == "" || *copiesPath == "" || *database == "" {
		return errors.New("verify needs -sent, -copies and -database")
	}
	var sent []sentLine
	if err := readJSONL(*sentPath, func(b []byte) error {
		var line sentLine
		if err := json.Unmarshal(b, &line); err != nil {
			return err
		}
		sent = append(sent, line)
		return nil
	}); err != nil {
		return err
	}
	var copies []copyLine
	if err := readJSONL(*copiesPath, func(b []byte) error {
		var line copyLine
		if err := json.Unmarshal(b, &line); err != nil {
			return err
		}
		copies = append(copies, line)
		return nil
	}); err != nil {
		return err
	}
	var ids []string
	for _, s := range sent {
		if _, ok := ciKinds[s.Event]; ok && s.GUID != "" {
			ids = append(ids, s.GUID)
		}
	}
	var runIDs []int64
	for _, c := range copies {
		if c.Kind == "check_run" && c.RunID != 0 {
			runIDs = append(runIDs, c.RunID)
		}
	}
	conn, err := pgx.Connect(ctx, *database)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	facts, runs, read, err := readRecord(ctx, conn, ids, slices.Compact(slices.Sorted(slices.Values(runIDs))))
	if err != nil {
		return fmt.Errorf("UNKNOWN: read Dispatch's record: %w", err)
	}
	problems := judge(sent, copies, facts, runs)
	return printVerdict(os.Stdout, sent, copies, read, problems)
}

// recordRead counts the rows readRecord read from each table.
type recordRead struct {
	Claims, Parked, Held, Runs int
}

// readRecord reads, by delivery GUID, the CI claims, parked rows and held rows of ids, and which
// check runs of runIDs have a ci_check_runs row, in one repeatable-read, read-only transaction.
func readRecord(ctx context.Context, conn *pgx.Conn, ids []string, runIDs []int64) (map[string]dbFacts, map[int64]bool, recordRead, error) {
	facts := map[string]dbFacts{}
	runs := map[int64]bool{}
	var read recordRead
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, nil, read, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	const batch = 10_000
	for start := 0; start < len(ids); start += batch {
		part := ids[start:min(start+batch, len(ids))]
		rows, err := tx.Query(ctx, `select delivery_id, effect from applied_deliveries
			where delivery_id = any($1) and left(effect, 3) = 'ci_'`, part)
		if err != nil {
			return nil, nil, read, err
		}
		var id, effect string
		if _, err := pgx.ForEachRow(rows, []any{&id, &effect}, func() error {
			f := facts[id]
			if f.Effects == nil {
				f.Effects = map[string]int{}
			}
			f.Effects[effect]++
			facts[id] = f
			read.Claims++
			return nil
		}); err != nil {
			return nil, nil, read, err
		}
		rows, err = tx.Query(ctx, `select delivery, kind, reason, stream_seq, stream_epoch from ci_event_parked
			where delivery = any($1)`, part)
		if err != nil {
			return nil, nil, read, err
		}
		var row parkedRow
		var seq int64
		if _, err := pgx.ForEachRow(rows, []any{&id, &row.Kind, &row.Reason, &seq, &row.Epoch}, func() error {
			row.Seq = uint64(seq)
			f := facts[id]
			f.Parked = append(f.Parked, row)
			facts[id] = f
			read.Parked++
			return nil
		}); err != nil {
			return nil, nil, read, err
		}
		rows, err = tx.Query(ctx, `select delivery_id from ci_event_held where delivery_id = any($1)`, part)
		if err != nil {
			return nil, nil, read, err
		}
		if _, err := pgx.ForEachRow(rows, []any{&id}, func() error {
			f := facts[id]
			f.Held++
			facts[id] = f
			read.Held++
			return nil
		}); err != nil {
			return nil, nil, read, err
		}
	}
	for start := 0; start < len(runIDs); start += batch {
		rows, err := tx.Query(ctx, `select check_run_id from ci_check_runs where check_run_id = any($1)`, runIDs[start:min(start+batch, len(runIDs))])
		if err != nil {
			return nil, nil, read, err
		}
		var runID int64
		if _, err := pgx.ForEachRow(rows, []any{&runID}, func() error {
			runs[runID] = true
			read.Runs++
			return nil
		}); err != nil {
			return nil, nil, read, err
		}
	}
	return facts, runs, read, nil
}

// printVerdict prints each problem as a MISMATCH line, then a summary of what was read, to w,
// and answers an error when there is any problem.
func printVerdict(w io.Writer, sent []sentLine, copies []copyLine, read recordRead, problems []string) error {
	byKind := map[string]int{}
	background := 0
	for _, s := range sent {
		if _, ok := ciKinds[s.Event]; ok {
			byKind[s.Event]++
		} else {
			background++
		}
	}
	for _, problem := range problems {
		fmt.Fprintln(w, "MISMATCH", problem)
	}
	verdict := "PASS"
	if len(problems) > 0 {
		verdict = "FAIL"
	}
	fmt.Fprintf(w, "verify: %s: CI deliveries %v, other deliveries %d, copies read %d, record rows read: %d CI claims, %d parked, %d held, %d check runs; %d mismatches\n",
		verdict, byKind, background, len(copies), read.Claims, read.Parked, read.Held, read.Runs, len(problems))
	if len(problems) > 0 {
		return fmt.Errorf("verify: %d mismatches", len(problems))
	}
	return nil
}
