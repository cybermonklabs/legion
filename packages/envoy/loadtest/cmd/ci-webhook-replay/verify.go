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

var ciKinds = map[string]string{
	"check_run":    "ci_check_run",
	"workflow_job": "ci_workflow_job",
	"workflow_run": "ci_workflow_run",
	"check_suite":  "ci_check_suite",
	"status":       "ci_status",
}

type parkedRow struct {
	Kind, Reason string
	Seq          uint64
	Epoch        int64
}

type dbFacts struct {
	Effects map[string]int
	Parked  []parkedRow
	Held    int
}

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
		// A copy holds the fields of the body sent (copy_sha256) or the whole body (sha256), which the
		// listener stores where a ci follower may match the delivery or a full stream refuses the
		// fields. Beside the fields it stores the whole body for a follower that registered before
		// its registry view applied the registration, or on a later attempt, so a delivery can have
		// two copies, one of them whole.
		whole := 0
		for _, c := range stored[id] {
			if c.SHA256 == s.SHA256 {
				whole++
			}
		}
		if n := len(stored[id]); n != 1 && (n != 2 || whole == 0) {
			problems = append(problems, fmt.Sprintf("%s %d copies on the stream, want 1, or 2 where one is the whole body a follower reads", prefix, n))
		}
		var c copyLine
		for _, seq := range slices.Sorted(maps.Keys(stored[id])) {
			c = stored[id][seq]
			switch {
			case c.Invalid != "":
				problems = append(problems, fmt.Sprintf("%s the copy at sequence %d: %s", prefix, seq, c.Invalid))
			case c.Kind != s.Event:
				problems = append(problems, fmt.Sprintf("%s the copy at sequence %d is under kind %s", prefix, seq, c.Kind))
			case c.SHA256 != s.SHA256 && (s.CopySHA256 == "" || c.SHA256 != s.CopySHA256):
				problems = append(problems, fmt.Sprintf("%s the copy at sequence %d holds an unexpected payload digest", prefix, seq))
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
		if f.Effects[effect] == 0 {
			problems = append(problems, fmt.Sprintf("%s no %s claim", prefix, effect))
		}
		if len(f.Parked) > 0 {
			problems = append(problems, fmt.Sprintf("%s parked: %+v", prefix, f.Parked))
		}
		if s.Event == "check_run" && len(stored[id]) > 0 && !runs[c.RunID] {
			problems = append(problems, fmt.Sprintf("%s no ci_check_runs row for check run %d", prefix, c.RunID))
		}
	}
	return problems
}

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

type recordRead struct {
	Claims, Parked, Held, Runs int
}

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
