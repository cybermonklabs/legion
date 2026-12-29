// Command zzcount gives every issue of a test database the task count that Dispatch's own code
// gives it, or puts back the counts that a capture file holds. It commits only what it has checked
// in its own transaction, and writes the three count columns of issues and their stamps alone.
package main

import (
	"context"
	"crypto/sha256"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// breaks are the faults that the step must catch: each is done after the counts are written.
var breaks = map[string]string{
	"title":       `update public.issues set title = title || ' ' where key = (select min(key) from public.issues)`,
	"updated":     `update public.issues set updated_at = updated_at + interval '1 microsecond' where key = (select min(key) from public.issues)`,
	"event":       `delete from public.events where id = (select min(id) from public.events)`,
	"text":        `update public.artifact_versions set markdown = markdown || ' ' where id = (select id from public.artifact_versions where markdown is not null order by id limit 1)`,
	"artifact":    `update public.artifacts set name = name || ' ' where id = (select id from public.artifacts order by id limit 1)`,
	"rule":        `update public.issue_task_progress_rules set rule = 'another' where issue_key = (select min(key) from public.issues)`,
	"version":     `update public.issues set tasks_version = tasks_version + 1 where key = (select min(key) from public.issues)`,
	"stamp":       `delete from public.issue_task_progress_rules where issue_key = (select min(key) from public.issues)`,
	"slow":        `select pg_sleep(4)`,
	"wrong count": `update public.issues set tasks_done = 1, tasks_total = 2 where key = (select min(key) from public.issues)`,
}

type count struct {
	number, done, total int32
}

func digests(ctx context.Context, tx pgx.Tx) (map[string]string, error) {
	var columns string
	if err := tx.QueryRow(ctx, `select string_agg(format('coalesce(t.%I::text, chr(2))', attname), ', ' order by attnum) from pg_attribute
		where attrelid = 'public.issues'::regclass and attnum > 0 and not attisdropped and attname not in ('tasks_done', 'tasks_total', 'tasks_version')`).Scan(&columns); err != nil {
		return nil, err
	}
	found := map[string]string{}
	for name, statement := range map[string]string{
		"issues":    `select concat_ws(' ', count(*), sum(hashtextextended(concat_ws(chr(1), ` + columns + `), 0)), max(updated_at)) from public.issues t`,
		"events":    `select concat_ws(' ', count(*), max(id), max(created_at), sum(hashtextextended(t::text, 0))) from public.events t`,
		"texts":     `select concat_ws(' ', count(*), sum(hashtextextended(concat_ws(chr(1), artifact_id, number, created_at, coalesce(sha256, chr(2)), coalesce(markdown, chr(2))), 0))) from public.artifact_versions t`,
		"artifacts": `select concat_ws(' ', count(*), sum(hashtextextended(t::text, 0))) from public.artifacts t`,
	} {
		var digest string
		if err := tx.QueryRow(ctx, statement).Scan(&digest); err != nil {
			return nil, fmt.Errorf("the digest of the %s: %w", name, err)
		}
		found[name] = digest
	}
	return found, nil
}

func reckoned(ctx context.Context, tx pgx.Tx) (map[string]count, error) {
	rows, err := tx.Query(ctx, `select i.key,
		coalesce((select v.number from public.artifacts a join public.artifact_versions v on v.artifact_id = a.id
			where a.issue_key = i.key and a.is_primary order by v.number desc limit 1), 0),
		coalesce((select `+versions.TextOf("v")+` from public.artifacts a join public.artifact_versions v on v.artifact_id = a.id
			where a.issue_key = i.key and a.is_primary and `+versions.IsDocument("v")+` order by v.number desc limit 1), '')
		from public.issues i`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found, longest, documents, tasks := map[string]count{}, 0, 0, 0
	for rows.Next() {
		var key, said string
		var number int32
		if err := rows.Scan(&key, &number, &said); err != nil {
			return nil, err
		}
		counted, err := pmdoc.CountTasksMarkdown(said)
		if err != nil {
			return nil, fmt.Errorf("the server cannot count the tasks of %s: %w", key, err)
		}
		found[key] = count{number, int32(counted.Done), int32(counted.Total)}
		longest, tasks = max(longest, len(said)), tasks+counted.Total
		if said != "" {
			documents++
		}
	}
	fmt.Printf("COUNT the server's code counted %d issues, %d of them with a text, the longest of %d bytes, %d tasks in all\n", len(found), documents, longest, tasks)
	return found, rows.Err()
}

func state(ctx context.Context, tx pgx.Tx) (issues, counts, stamps, owed int, err error) {
	err = tx.QueryRow(ctx, `select count(*), count(*) filter (where tasks_done is not null or tasks_total is not null or tasks_version is not null),
		(select count(*) from public.issue_task_progress_rules), (select count(*) from public.task_progress_owed) from public.issues`).Scan(&issues, &counts, &stamps, &owed)
	return issues, counts, stamps, owed, err
}

// captured is every count and stamp as a text: a line for each issue in the order of the keys, with
// tasks_version, tasks_done, tasks_total, counted_version and rule, and \N where there is none.
func captured(ctx context.Context, tx pgx.Tx) (string, error) {
	var text string
	err := tx.QueryRow(ctx, `select coalesce(string_agg(concat_ws(chr(9), coalesce(i.key, r.issue_key), coalesce(i.tasks_version::text, '\N'), coalesce(i.tasks_done::text, '\N'),
		coalesce(i.tasks_total::text, '\N'), coalesce(r.counted_version::text, '\N'), coalesce(r.rule, '\N')), chr(10) order by coalesce(i.key, r.issue_key) collate "C"), '')
		from public.issues i full join public.issue_task_progress_rules r on r.issue_key = i.key`).Scan(&text)
	return text + "\n", err
}

func write(ctx context.Context, tx pgx.Tx, fault, original string) error {
	issues, counts, stamps, owed, err := state(ctx, tx)
	if err != nil {
		return err
	}
	if issues == 0 || counts != 0 || stamps != 0 || owed != 0 {
		return fmt.Errorf("nothing is written: of %d issues %d have a count, %d stamps stand and %d issues are owed a count", issues, counts, stamps, owed)
	}
	if stands, err := captured(ctx, tx); err != nil || stands != original {
		return fmt.Errorf("nothing is written: the capture is not the state that stands (%v)", err)
	}
	want, err := reckoned(ctx, tx)
	if err != nil {
		return err
	}
	for key, c := range want {
		if c.total != 0 {
			return fmt.Errorf("nothing is written: the document of %s has %d tasks, and this step is for documents without one", key, c.total)
		}
	}
	if len(want) != issues {
		return fmt.Errorf("%d issues counted, not %d", len(want), issues)
	}
	var keys []string
	var number, done, total []int32
	for key, c := range want {
		keys, number, done, total = append(keys, key), append(number, c.number), append(done, c.done), append(total, c.total)
	}
	if _, err := tx.Exec(ctx, `update public.issues i set tasks_done = c.done, tasks_total = c.total, tasks_version = c.number
		from unnest($1::text[], $2::int[], $3::int[], $4::int[]) c(key, done, total, number) where c.key = i.key`, keys, done, total, number); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into public.issue_task_progress_rules (issue_key, counted_version, rule)
		select key, number, $3 from unnest($1::text[], $2::int[]) c(key, number)`, keys, number, docs.TaskProgressRule); err != nil {
		return err
	}
	if fault != "" {
		if _, err := tx.Exec(ctx, breaks[fault]); err != nil {
			return fmt.Errorf("the break %s: %w", fault, err)
		}
	}
	return check(ctx, tx, want)
}

func check(ctx context.Context, tx pgx.Tx, want map[string]count) error {
	issues, counts, stamps, owed, err := state(ctx, tx)
	if err != nil {
		return err
	}
	var drift int
	if err := tx.QueryRow(ctx, `select count(*) from public.issues i where `+docs.TaskProgressDrift).Scan(&drift); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `select i.key, coalesce(i.tasks_version, -1), coalesce(i.tasks_done, -1), coalesce(i.tasks_total, -1), coalesce(r.counted_version, -1), coalesce(r.rule, '')
		from public.issues i left join public.issue_task_progress_rules r on r.issue_key = i.key`)
	if err != nil {
		return err
	}
	defer rows.Close()
	same, unlike := 0, []string{}
	for rows.Next() {
		var key, rule string
		var stamped int32
		var c count
		if err := rows.Scan(&key, &c.number, &c.done, &c.total, &stamped, &rule); err != nil {
			return err
		}
		if c == want[key] && stamped == c.number && rule == docs.TaskProgressRule {
			same++
		} else {
			unlike = append(unlike, key)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if drift != 0 || same != issues || counts != issues || stamps != issues || owed != 0 {
		return fmt.Errorf("of %d issues %d stand as counted, %d counts and %d stamps, %d owed, and the server would count %d again; unlike %v", issues, same, counts, stamps, owed, drift, unlike[:min(len(unlike), 3)])
	}
	fmt.Printf("COUNT %d of %d issues hold the server's own count with a stamp of %s; the server would count none again\n", same, issues, docs.TaskProgressRule)
	return nil
}

func undo(ctx context.Context, tx pgx.Tx, original string) error {
	var keys, rules []string
	var columns [4][]*int32
	stamped := []bool{}
	for line := range strings.Lines(original) {
		fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(fields) != 6 {
			return fmt.Errorf("the capture has a line of %d fields", len(fields))
		}
		for i := range columns {
			var value *int32
			if fields[i+1] != `\N` {
				number, err := strconv.ParseInt(fields[i+1], 10, 32)
				if err != nil {
					return err
				}
				held := int32(number)
				value = &held
			}
			columns[i] = append(columns[i], value)
		}
		keys, rules, stamped = append(keys, fields[0]), append(rules, fields[5]), append(stamped, fields[5] != `\N`)
	}
	if _, err := tx.Exec(ctx, `update public.issues i set tasks_version = c.number, tasks_done = c.done, tasks_total = c.total
		from unnest($1::text[], $2::int[], $3::int[], $4::int[]) c(key, number, done, total) where c.key = i.key`, keys, columns[0], columns[1], columns[2]); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from public.issue_task_progress_rules`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into public.issue_task_progress_rules (issue_key, counted_version, rule)
		select key, number, rule from unnest($1::text[], $2::int[], $3::text[], $4::bool[]) c(key, number, rule, stamped) where stamped`, keys, columns[3], rules, stamped); err != nil {
		return err
	}
	if stands, err := captured(ctx, tx); err != nil || stands != original {
		return fmt.Errorf("the state is not the captured one (%v)", err)
	}
	fmt.Printf("COUNT the %d issues hold what the capture holds, byte for byte\n", len(keys))
	return nil
}

func run(ctx context.Context, dsn, act, fault, file string) error {
	var original string
	if act != "capture" && act != "check" {
		held, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		original = string(held)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []string{
		`set local statement_timeout = 0`, `set local max_parallel_workers_per_gather = 6`,
		`lock table public.issues, public.issue_task_progress_rules, public.task_progress_owed in share row exclusive mode`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	before, err := digests(ctx, tx)
	if err != nil {
		return err
	}
	switch act {
	case "dry", "write":
		err = write(ctx, tx, fault, original)
	case "undo":
		err = undo(ctx, tx, original)
	case "capture":
		if original, err = captured(ctx, tx); err == nil {
			err = os.WriteFile(file, []byte(original), 0o600)
		}
	case "check":
		var want map[string]count
		if want, err = reckoned(ctx, tx); err == nil {
			err = check(ctx, tx, want)
		}
	}
	if err != nil {
		return err
	}
	after, err := digests(ctx, tx)
	if err != nil {
		return err
	}
	for name, digest := range before {
		if after[name] != digest {
			return fmt.Errorf("the %s moved from %s to %s", name, digest, after[name])
		}
	}
	if act == "capture" {
		fmt.Printf("COUNT capture of %d issues, sha256 %x\n", strings.Count(original, "\n"), sha256.Sum256([]byte(original)))
		return nil
	}
	if act == "dry" || act == "check" {
		fmt.Printf("COUNT %s passed and wrote nothing\n", act)
		return nil
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	fmt.Printf("COUNT %s is committed; unmoved: issues %s | events %s | texts %s | artifacts %s\n", act, after["issues"], after["events"], after["texts"], after["artifacts"])
	return nil
}

func main() {
	fault := flag.String("break", "", "a fault to plant before the checks")
	file := flag.String("capture", "", "the file of the counts as they stood")
	flag.Parse()
	act := flag.Arg(0)
	if _, known := breaks[*fault]; (*fault != "" && !known) || !slices.Contains([]string{"capture", "dry", "write", "undo", "check"}, act) || (*file == "" && act != "check") || os.Getenv("ZZ_DSN") == "" {
		fmt.Fprintln(os.Stderr, "usage: ZZ_DSN=<dsn> zzcount -capture <file> [-break <fault>] capture|dry|write|undo, or zzcount check")
		os.Exit(2)
	}
	if err := run(context.Background(), os.Getenv("ZZ_DSN"), act, *fault, *file); err != nil {
		fmt.Printf("COUNT FAIL %s, rolled back: %v\n", act, err)
		os.Exit(1)
	}
}
