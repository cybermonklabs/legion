//go:build testhooks

package roundtrips_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/itemblocks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

const (
	roundTripHandlerItems  = 3
	roundTripHandlerSample = roundTripHandlerItems - 2
)

type roundTripUnit struct {
	ids    []string
	tokens []string
}

type roundTripCopiedTable struct {
	table, owner, order, conflict, serial string
}

var roundTripCopiedTables = []roundTripCopiedTable{
	{table: "events", owner: "t.payload->>'id'", order: "t.id"},
	{table: "graph_nodes", owner: "t.id"},
	{table: "graph_tuples", owner: "t.from_id", order: "t.seq", serial: "seq"},
	{table: "asks", owner: "t.id::text"},
	{table: "comments", owner: "t.id::text", order: "t.created_at, t.id"},
	{table: "ask_blocks", owner: "t.ask_id::text", order: "t.block_id"},
	{table: "ask_block_texts", owner: "t.ask_id::text", order: "t.revision, t.block_id"},
	{table: "ask_block_state", owner: "t.ask_id::text", conflict: "ask_id"},
	{table: "ask_followers", owner: "t.ask_id::text"},
	{table: "related_checks", owner: "t.source_ask_id::text"},
	{table: "comment_blocks", owner: "t.comment_id::text", order: "t.block_id"},
	{table: "comment_block_texts", owner: "t.comment_id::text", order: "t.revision, t.block_id"},
	{table: "comment_block_state", owner: "t.comment_id::text", conflict: "comment_id"},
	{table: "refs", owner: "t.from_id"},
	{table: "comment_block_refs", owner: "t.comment_id::text"},
}

var roundTripSum = regexp.MustCompile(`\b[0-9a-f]{64}\b`)

const roundTripStoredTime = "2006-01-02T15:04:05.999999-07:00"

type roundTripTemplate struct {
	texts []string
	slots []int
}

func newRoundTripTemplate(t *testing.T, row map[string]any, marks *strings.Replacer) roundTripTemplate {
	t.Helper()
	encoded, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	marked := marks.Replace(string(encoded))
	var template roundTripTemplate
	for {
		start := strings.IndexByte(marked, 1)
		if start < 0 {
			break
		}
		end := start + strings.IndexByte(marked[start:], 2)
		slot, err := strconv.Atoi(marked[start+1 : end])
		if err != nil {
			t.Fatalf("read the mark %q: %v", marked[start:end+1], err)
		}
		template.texts = append(template.texts, marked[:start])
		template.slots = append(template.slots, slot)
		marked = marked[end+1:]
	}
	template.texts = append(template.texts, marked)
	return template
}

func roundTripMark(slot int) string {
	return "\x01" + strconv.Itoa(slot) + "\x02"
}

func (template roundTripTemplate) Write(into *strings.Builder, values []string) {
	for i, slot := range template.slots {
		into.WriteString(template.texts[i])
		into.WriteString(values[slot])
	}
	into.WriteString(template.texts[len(template.texts)-1])
}

func copyRoundTripUnit(t *testing.T, database *store.Store, source roundTripUnit, from, to int, tokens func(i int) []string) []roundTripUnit {
	t.Helper()
	if to <= from {
		return nil
	}
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the copies of %v: %v", source.tokens, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	rows := map[string][]map[string]any{}
	var whole bytes.Buffer
	for _, copied := range roundTripCopiedTables {
		order := ""
		if copied.order != "" {
			order = " order by " + copied.order
		}
		rows[copied.table] = roundTripJSONRows(t, tx, `select to_jsonb(t) - $2::text from `+copied.table+` t where `+copied.owner+` = any($1::text[])`+order, source.ids, copied.serial)
		for _, row := range rows[copied.table] {
			encoded, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			whole.Write(encoded)
		}
	}
	sources := rows["events"]
	if len(sources) == 0 {
		t.Fatalf("the source of %v has no event", source.tokens)
	}

	texts := map[string]string{}
	var askSources, commentSources []string
	for _, row := range rows["comments"] {
		texts[row["body"].(string)] = "comment"
		commentSources = append(commentSources, row["id"].(string))
	}
	for _, row := range rows["asks"] {
		texts[row["question"].(string)] = "ask"
		askSources = append(askSources, row["id"].(string))
	}
	written := slices.Sorted(maps.Keys(texts))
	kinds := make([]string, len(written))
	sums := map[string]bool{}
	modes := map[string][]pmdoc.DisplayMode{}
	for i, text := range written {
		kinds[i] = texts[text]
		for _, sum := range roundTripTextSums(kinds[i], text) {
			sums[sum] = true
		}
		modes[text] = roundTripTreeModes(t, tx, text, texttrees.ModeOfKind(kinds[i]))
	}
	for _, found := range roundTripSum.FindAllString(whole.String(), -1) {
		if !sums[found] {
			t.Fatalf("the source rows of %v hold the sum %s of no text a copy rewrites", source.tokens, found)
		}
	}

	count := to - from
	instants := roundTripInstants(rows)
	base := roundTripBase(t, tx, count*(len(instants)+1))
	allocated := roundTripEventIDs(t, tx, len(sources)*count)
	olds := map[string]int{}
	owners := make([]string, len(sources))
	seqs := map[string]int64{}
	for j, event := range sources {
		olds[string(event["id"].(json.Number))] = j
		owners[j] = roundTripEventOwner(t, event)
		if _, read := seqs[owners[j]]; !read {
			seqs[owners[j]] = roundTripOwnerSeq(t, tx, owners[j])
		}
	}

	sentinel := "round trip " + uuid.NewString()
	sourceSlots := roundTripSlots{ids: source.ids, tokens: source.tokens, texts: written, instants: instants}
	for _, row := range rows["related_checks"] {
		sourceSlots.related = append(sourceSlots.related, row["id"].(string))
	}
	for j := range sources {
		sourceSlots.events = append(sourceSlots.events, fmt.Sprintf(`"%s id %d"`, sentinel, j))
		sourceSlots.seqs = append(sourceSlots.seqs, fmt.Sprintf(`"%s seq %d"`, sentinel, j))
	}
	froms := sourceSlots.append(nil, kinds)
	marks := make([]string, 0, 2*len(froms))
	for i, value := range froms {
		marks = append(marks, value, roundTripMark(i))
	}
	marker := strings.NewReplacer(marks...)
	renumber := func(row map[string]any, column string) {
		if value, ok := row[column].(json.Number); ok {
			if j, ok := olds[string(value)]; ok {
				row[column] = fmt.Sprintf("%s id %d", sentinel, j)
			}
		}
	}
	templates := map[string][]roundTripTemplate{}
	for _, table := range roundTripCopiedTables {
		for _, sourceRow := range rows[table.table] {
			row := maps.Clone(sourceRow)
			if table.table == "events" {
				row["seq"] = fmt.Sprintf("%s seq %d", sentinel, olds[string(row["id"].(json.Number))])
				renumber(row, "id")
				if payload, ok := row["payload"].(map[string]any); ok {
					payload = maps.Clone(payload)
					renumber(payload, "opened_event_id")
					row["payload"] = payload
				}
			}
			renumber(row, "source_event")
			renumber(row, "source_seq")
			templates[table.table] = append(templates[table.table], newRoundTripTemplate(t, row, marker))
		}
	}

	copied := map[string]*strings.Builder{}
	for _, table := range roundTripCopiedTables {
		copied[table.table] = &strings.Builder{}
	}
	copySlots := roundTripSlots{
		related: make([]string, len(sourceSlots.related)), texts: make([]string, len(written)), instants: make([]time.Time, len(instants)),
		events: make([]string, len(sources)), seqs: make([]string, len(sources)),
	}
	values := make([]string, 0, len(froms))
	copies := make([]roundTripUnit, 0, count)
	var trees []texttrees.ModeText
	for k := range count {
		target := roundTripUnit{ids: make([]string, len(source.ids)), tokens: tokens(from + k)}
		if len(target.tokens) != len(source.tokens) {
			t.Fatalf("copy %d of %v names %d tokens, want %d", from+k, source.tokens, len(target.tokens), len(source.tokens))
		}
		for i := range source.ids {
			target.ids[i] = uuid.NewString()
		}
		copies = append(copies, target)
		copySlots.ids, copySlots.tokens = target.ids, target.tokens
		for i := range copySlots.related {
			copySlots.related[i] = uuid.NewString()
		}
		var retexts []string
		for i, token := range source.tokens {
			retexts = append(retexts, token, target.tokens[i])
		}
		retext := strings.NewReplacer(retexts...)
		for i, text := range written {
			copySlots.texts[i] = retext.Replace(text)
			if copySlots.texts[i] == text {
				t.Fatalf("copy %d of %v leaves the text %q as it is", from+k, source.tokens, text)
			}
			for _, mode := range modes[text] {
				trees = append(trees, texttrees.ModeText{Mode: mode, Text: copySlots.texts[i]})
			}
		}
		for rank, instant := range instants {
			copySlots.instants[rank] = base.Add(time.Duration(k*(len(instants)+1)+rank) * time.Microsecond).In(instant.Location())
		}
		for j, owner := range owners {
			seqs[owner]++
			copySlots.events[j], copySlots.seqs[j] = strconv.FormatInt(allocated[k*len(sources)+j], 10), strconv.FormatInt(seqs[owner], 10)
		}
		values = copySlots.append(values[:0], kinds)
		for _, table := range roundTripCopiedTables {
			into := copied[table.table]
			for _, template := range templates[table.table] {
				if into.Len() > 0 {
					into.WriteByte(',')
				}
				template.Write(into, values)
			}
		}
	}

	for _, table := range roundTripCopiedTables {
		if len(rows[table.table]) == 0 {
			continue
		}
		insertRoundTripRows(t, tx, table, rows[table.table][0], "["+copied[table.table].String()+"]", len(rows[table.table])*count)
	}
	for owner := range seqs {
		roundTripSettleOwner(t, tx, owner)
	}
	roundTripSettleOwed(t, tx, "ask", roundTripCopiedIDs(askSources, source, copies))
	roundTripSettleOwed(t, tx, "comment", roundTripCopiedIDs(commentSources, source, copies))
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the copies of %v: %v", source.tokens, err)
	}
	storeRoundTripTrees(t, database, trees)
	return copies
}

type roundTripSlots struct {
	ids, related, tokens, texts []string
	instants                    []time.Time
	events, seqs                []string
}

func (slots roundTripSlots) append(into, kinds []string) []string {
	into = append(into, slots.ids...)
	into = append(into, slots.related...)
	into = append(into, slots.tokens...)
	for i, text := range slots.texts {
		into = append(into, roundTripTextSums(kinds[i], text)...)
	}
	for _, instant := range slots.instants {
		into = append(into, instant.Format(roundTripStoredTime), instant.UTC().Format(time.RFC3339Nano))
	}
	into = append(into, slots.events...)
	return append(into, slots.seqs...)
}

func insertRoundTripRows(t *testing.T, tx pgx.Tx, table roundTripCopiedTable, first map[string]any, rows string, want int) {
	t.Helper()
	columns := make([]string, 0, len(first))
	for column := range first {
		columns = append(columns, pgx.Identifier{column}.Sanitize())
	}
	slices.Sort(columns)
	list := strings.Join(columns, ", ")
	statement := `insert into ` + table.table + ` (` + list + `) select ` + list + ` from jsonb_populate_recordset(null::` + table.table + `, $1::jsonb)`
	if table.conflict != "" {
		key := pgx.Identifier{table.conflict}.Sanitize()
		var updates []string
		for _, column := range columns {
			if column != key {
				updates = append(updates, column+" = excluded."+column)
			}
		}
		statement += ` on conflict (` + table.conflict + `) do update set ` + strings.Join(updates, ", ")
	}
	tag, err := tx.Exec(t.Context(), statement, rows)
	if err != nil {
		t.Fatalf("copy %d %s rows: %v", want, table.table, err)
	}
	if tag.RowsAffected() != int64(want) {
		t.Fatalf("copied %d %s rows, want %d", tag.RowsAffected(), table.table, want)
	}
}

func roundTripCopiedIDs(ids []string, source roundTripUnit, copies []roundTripUnit) []string {
	var copied []string
	for _, id := range ids {
		at := slices.Index(source.ids, id)
		for _, target := range copies {
			copied = append(copied, target.ids[at])
		}
	}
	return copied
}

func roundTripEventOwner(t *testing.T, event map[string]any) string {
	t.Helper()
	for _, column := range []string{"issue_key", "artifact_id", "project_key"} {
		if value, ok := event[column].(string); ok {
			return column + "=" + value
		}
	}
	t.Fatalf("event %v has no owner", event["id"])
	return ""
}

func roundTripTextSums(kind, body string) []string {
	if kind == "ask" {
		parts := refs.AskParts(model.Ask{Question: body})
		hashes := make([]string, len(parts))
		for i, part := range parts {
			hashes[i] = part.Hash
		}
		return []string{parts[0].Hash, itemblocks.BodySHA256(strings.Join(hashes, "\n"))}
	}
	sums := []string{itemblocks.BodySHA256(body)}
	for _, block := range itemblocks.Split(body) {
		sums = append(sums, block.Hash)
	}
	return sums
}

func roundTripJSONRows(t *testing.T, tx pgx.Tx, statement string, args ...any) []map[string]any {
	t.Helper()
	rows, err := tx.Query(t.Context(), statement, args...)
	if err != nil {
		t.Fatalf("read %s: %v", statement, err)
	}
	defer rows.Close()
	var read []map[string]any
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan %s: %v", statement, err)
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var row map[string]any
		if err := decoder.Decode(&row); err != nil {
			t.Fatalf("decode a row of %s: %v", statement, err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s: %v", statement, err)
	}
	return read
}

func roundTripInstants(rows map[string][]map[string]any) []time.Time {
	seen := map[time.Time]bool{}
	var instants []time.Time
	for _, table := range rows {
		for _, row := range table {
			for _, value := range row {
				text, ok := value.(string)
				if !ok {
					continue
				}
				instant, err := time.Parse(time.RFC3339Nano, text)
				if err != nil || seen[instant.UTC()] {
					continue
				}
				seen[instant.UTC()] = true
				instants = append(instants, instant)
			}
		}
	}
	slices.SortFunc(instants, func(a, b time.Time) int { return a.Compare(b) })
	return instants
}

func roundTripBase(t *testing.T, tx pgx.Tx, microseconds int) time.Time {
	t.Helper()
	var now time.Time
	if err := tx.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the clock: %v", err)
	}
	return now.Add(-time.Duration(microseconds+1) * time.Microsecond).Truncate(time.Microsecond)
}

func roundTripEventIDs(t *testing.T, tx pgx.Tx, count int) []int64 {
	t.Helper()
	var ids []int64
	if err := tx.QueryRow(t.Context(), `select coalesce(array_agg(nextval('events_id_seq')), '{}') from generate_series(1, $1::int)`, count).Scan(&ids); err != nil {
		t.Fatalf("take %d event ids: %v", count, err)
	}
	slices.Sort(ids)
	return ids
}

var roundTripOwners = map[string]struct{ read, settle string }{
	"issue_key": {`select last_seq from issues where key = $1`, `
		update issues i set last_seq = e.seq, last_event_at = e.created_at, last_event_at_seq = e.seq,
			updated_at = greatest(i.updated_at, e.created_at)
		from (select seq, created_at from events where issue_key = $1 order by seq desc limit 1) e where i.key = $1`},
	"artifact_id": {`select last_seq from artifacts where id = $1::uuid`, `
		update artifacts a set last_seq = e.seq
		from (select seq from events where artifact_id = $1::uuid order by seq desc limit 1) e where a.id = $1::uuid`},
	"project_key": {`select last_seq from projects where key = $1`, `
		update projects p set last_seq = e.seq
		from (select seq from events where project_key = $1 order by seq desc limit 1) e where p.key = $1`},
}

func roundTripOwnerSeq(t *testing.T, tx pgx.Tx, owner string) int64 {
	t.Helper()
	column, key, _ := strings.Cut(owner, "=")
	var seq int64
	if err := tx.QueryRow(t.Context(), roundTripOwners[column].read, key).Scan(&seq); err != nil {
		t.Fatalf("read the last event sequence of %s: %v", owner, err)
	}
	return seq
}

func roundTripSettleOwner(t *testing.T, tx pgx.Tx, owner string) {
	t.Helper()
	column, key, _ := strings.Cut(owner, "=")
	if tag, err := tx.Exec(t.Context(), roundTripOwners[column].settle, key); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the last event sequence of %s: %d rows, %v", owner, tag.RowsAffected(), err)
	}
}

func roundTripSettleOwed(t *testing.T, tx pgx.Tx, kind string, ids []string) {
	t.Helper()
	if len(ids) == 0 {
		return
	}
	for _, statement := range []string{`
		with grammar as (delete from refs_grammar_owed where kind = $1 and id = any($2::uuid[]))
		delete from refs_forms_owed where kind = $1 and id = any($2::uuid[])`, `
		with seed as (delete from refs_decisions_forms_seed_owed where kind = $1 and id = any($2::uuid[])),
		     decisions as (delete from refs_decisions_forms_owed where kind = $1 and id = any($2::uuid[])),
		     stored as (delete from refs_store_forms_owed where kind = $1 and id = any($2::uuid[])),
		     result as (delete from refs_result_forms_owed where kind = $1 and id = any($2::uuid[])),
		     one_source_seed as (delete from refs_one_source_seed_owed where kind = $1 and id = any($2::uuid[]))
		delete from refs_one_source_owed where kind = $1 and id = any($2::uuid[])`,
	} {
		if _, err := tx.Exec(t.Context(), statement, kind, ids); err != nil {
			t.Fatalf("settle the index the copied %ss owe: %v", kind, err)
		}
	}
}

func roundTripTreeModes(t *testing.T, tx pgx.Tx, text string, want pmdoc.DisplayMode) []pmdoc.DisplayMode {
	t.Helper()
	var modes []int16
	if err := tx.QueryRow(t.Context(), `
		select coalesce(array_agg(mode order by mode), '{}') from text_trees
		where sum = sha256(convert_to($1, 'UTF8')) and version = $2
	`, text, pmdoc.DisplayTreeVersionNow()).Scan(&modes); err != nil {
		t.Fatalf("read the stored tree modes of %q: %v", text, err)
	}
	read := make([]pmdoc.DisplayMode, len(modes))
	for i, mode := range modes {
		read[i] = pmdoc.DisplayMode(mode)
	}
	if !slices.Contains(read, want) {
		t.Fatalf("the source text %q holds stored trees in the modes %v, want one in mode %d", text, read, want)
	}
	return read
}

func storeRoundTripTrees(t *testing.T, database *store.Store, texts []texttrees.ModeText) {
	t.Helper()
	if len(texts) == 0 {
		return
	}
	if err := texttrees.For(database).StoreModes(t.Context(), texts); err != nil {
		t.Fatalf("store the display trees of %d copied texts: %v", len(texts), err)
	}
}

func roundTripCopyStatement(t *testing.T, tx pgx.Tx, table string, set map[string]string, from string) string {
	t.Helper()
	rows, err := tx.Query(t.Context(), `
		select column_name from information_schema.columns
		where table_schema = 'public' and table_name = $1 and is_generated = 'NEVER'
		order by ordinal_position`, table)
	if err != nil {
		t.Fatalf("read the columns of %s: %v", table, err)
	}
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the columns of %s: %v", table, err)
	}
	serial := ""
	for _, copied := range roundTripCopiedTables {
		if copied.table == table {
			serial = copied.serial
		}
	}
	var names, values []string
	for _, column := range columns {
		if column == serial {
			continue
		}
		name := pgx.Identifier{column}.Sanitize()
		value, overridden := set[column]
		if !overridden {
			value = "t." + name
		}
		names = append(names, name)
		values = append(values, value)
	}
	return `insert into ` + table + ` (` + strings.Join(names, ", ") + `) select ` + strings.Join(values, ", ") + ` from ` + from
}

func roundTripChainBase(t *testing.T, tx pgx.Tx, after time.Time, count int) time.Time {
	t.Helper()
	base := roundTripBase(t, tx, count)
	if first := after.Add(time.Microsecond).Truncate(time.Microsecond); !base.After(first) {
		return first
	}
	return base
}

func copyRoundTripRewordings(t *testing.T, database *store.Store, askID string, from, to int, wording func(i int) string) {
	t.Helper()
	if to <= from {
		return
	}
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the rewordings: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var sourceEvent int64
	var issueKey, question string
	var editedAt time.Time
	var textRevision, revision int
	if err := tx.QueryRow(ctx, `
		select e.id, e.issue_key, a.question, a.edited_at, b.changed_revision, s.revision
		from events e join asks a on a.id = $1::text::uuid join ask_block_state s on s.ask_id = a.id
		join ask_blocks b on b.ask_id = a.id and b.block_id = 'b1'
		where e.type = 'ask.edited' and e.payload->>'id' = $1::text
		order by e.id desc limit 1`, askID).Scan(&sourceEvent, &issueKey, &question, &editedAt, &textRevision, &revision); err != nil {
		t.Fatalf("read the last rewording of ask %s: %v", askID, err)
	}
	if question != wording(from-1) {
		t.Fatalf("ask %s reads %q before its copied rewordings, want %q", askID, question, wording(from-1))
	}
	count := to - from
	base := roundTripChainBase(t, tx, editedAt, count)
	ids := roundTripEventIDs(t, tx, count)
	seq := roundTripOwnerSeq(t, tx, "issue_key="+issueKey)
	events := roundTripCopyStatement(t, tx, "events", map[string]string{
		"id": "c.id", "seq": "c.seq", "created_at": "c.at",
		"payload": `t.payload || jsonb_build_object('question', c.question, 'edited_at', c.edited_at,
			'previous', t.payload->'previous' || jsonb_build_object('question', c.previous))`,
	}, `events t cross join unnest($2::bigint[], $3::bigint[], $4::timestamptz[], $5::text[], $6::text[], $7::text[])
		with ordinality as c(id, seq, at, question, edited_at, previous, k) where t.id = $1 order by c.k`)
	texts := roundTripCopyStatement(t, tx, "ask_block_texts", map[string]string{"revision": "c.revision", "text": "c.text"},
		`ask_block_texts t cross join unnest($3::int[], $4::text[]) with ordinality as c(revision, text, k)
		where t.ask_id = $1::uuid and t.block_id = 'b1' and t.revision = $2 order by c.k`)
	seqs, ats, wordings, editedAts, previous, revisions := make([]int64, count), make([]time.Time, count), make([]string, count),
		make([]string, count), make([]string, count), make([]int, count)
	var trees []texttrees.ModeText
	for k := range count {
		seqs[k], ats[k], wordings[k], previous[k], revisions[k] = seq+int64(k)+1, base.Add(time.Duration(k)*time.Microsecond), wording(from+k), wording(from+k-1), revision+k+1
		editedAts[k] = ats[k].UTC().Format(time.RFC3339Nano)
		trees = append(trees, texttrees.ModeText{Mode: texttrees.ModeOfKind("ask"), Text: wordings[k]})
	}
	batch := &pgx.Batch{}
	batch.Queue(events, sourceEvent, ids, seqs, ats, wordings, editedAts, previous)
	batch.Queue(texts, askID, textRevision, revisions, wordings)
	for k := range count {
		batch.Queue(`update asks set question = $2, edited_at = $3 where id = $1::uuid`, askID, wordings[k], ats[k])
	}
	reworded := refs.AskParts(model.Ask{Question: wordings[count-1]})[0]
	batch.Queue(`
		update ask_blocks set excerpt = $2, text_sha256 = $3, changed_revision = $4, changed_at = $5
		where ask_id = $1::uuid and block_id = 'b1'`, askID, roundTripExcerpt(reworded.Text), reworded.Hash, revisions[count-1], ats[count-1])
	queueRoundTripAskState(batch, askID, revisions[count-1], 0)
	sendRoundTripChain(t, tx, batch, "the rewordings of ask "+askID)
	roundTripSettleOwner(t, tx, "issue_key="+issueKey)
	roundTripSettleOwed(t, tx, "ask", []string{askID})
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the rewordings of ask %s: %v", askID, err)
	}
	storeRoundTripTrees(t, database, trees)
}

func copyRoundTripAnswers(t *testing.T, database *store.Store, askID string, from, to int, text func(i int) string) {
	t.Helper()
	if to <= from {
		return
	}
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the answers: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var sourceEvent int64
	var issueKey string
	var stored []byte
	var revision, nextBlock int
	if err := tx.QueryRow(ctx, `
		select e.id, e.issue_key, a.answer, s.revision, s.next_block
		from events e join asks a on a.id = $1::text::uuid join ask_block_state s on s.ask_id = a.id
		where e.type = 'ask.answered' and e.payload->>'id' = $1::text
		order by e.id desc limit 1`, askID).Scan(&sourceEvent, &issueKey, &stored, &revision, &nextBlock); err != nil {
		t.Fatalf("read the last answer of ask %s: %v", askID, err)
	}
	var answer map[string]any
	var answered model.AskAnswer
	if err := errors.Join(json.Unmarshal(stored, &answer), json.Unmarshal(stored, &answered)); err != nil {
		t.Fatal(err)
	}
	if answered.Text == nil || *answered.Text != text(from-1) {
		t.Fatalf("ask %s holds the answer %s before its copied answers, want the text %q", askID, stored, text(from-1))
	}
	parts := readRoundTripAnswerParts(t, tx, askID, nextBlock, roundTripAnswerPart(answered))
	count := to - from
	base := roundTripChainBase(t, tx, answered.At, count)
	ids := roundTripEventIDs(t, tx, count)
	seq := roundTripOwnerSeq(t, tx, "issue_key="+issueKey)
	events := roundTripCopyStatement(t, tx, "events", map[string]string{
		"id": "c.id", "seq": "c.seq", "created_at": "c.at",
		"payload": `t.payload || jsonb_build_object('answer', c.answer, 'previous_answer', c.previous)`,
	}, `events t cross join unnest($2::bigint[], $3::bigint[], $4::timestamptz[], $5::jsonb[], $6::jsonb[])
		with ordinality as c(id, seq, at, answer, previous, k) where t.id = $1 order by c.k`)
	written := roundTripCopyStatement(t, tx, "ask_blocks", map[string]string{
		"block_id": "$3::text", "node_id": "'ask/' || t.ask_id || '#' || $3::text", "position": "$4::int", "text_sha256": "$5::text",
		"excerpt": "$6::text", "created_at": "$7::timestamptz", "made_at": "$7::timestamptz", "changed_at": "$7::timestamptz",
		"changed_revision": "$8::int", "removed_at": "null",
	}, `ask_blocks t where t.ask_id = $1::uuid and t.block_id = $2`) + `
		on conflict (ask_id, block_id) do update set position = excluded.position, type = excluded.type, text_sha256 = excluded.text_sha256,
			excerpt = excluded.excerpt, changed_revision = excluded.changed_revision, changed_at = excluded.changed_at, removed_at = null,
			made_by = excluded.made_by`
	tuples := roundTripCopyStatement(t, tx, "graph_tuples", map[string]string{
		"at": "c.at", "source_event": "c.event",
		"to_id": "case t.kind when 'answer' then c.text when 'answered_at' then c.at_text else t.to_id end",
	}, `graph_tuples t cross join unnest($2::timestamptz[], $3::bigint[], $4::text[], $5::text[])
		with ordinality as c(at, event, text, at_text, k) where t.source_event = $1 order by c.k, t.seq`)
	seqs, ats, answers, previous := make([]int64, count), make([]time.Time, count), make([]string, count), make([]string, count)
	texts, atTexts, blocks, replaced, sums, excerpts := make([]string, count), make([]string, count), make([]string, count),
		make([]string, count), make([]string, count), make([]string, count)
	textBlocks, textRevisions, blockTexts := make([]string, 0, 2*count), make([]int, 0, 2*count), make([]*string, 0, 2*count)
	var trees []texttrees.ModeText
	for k := range count {
		seqs[k], ats[k], texts[k] = seq+int64(k)+1, base.Add(time.Duration(k)*time.Microsecond), text(from+k)
		atTexts[k] = ats[k].UTC().Format(time.RFC3339Nano)
		answer["at"], answer["text"] = atTexts[k], texts[k]
		current, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		answers[k] = string(current)
		previous[k] = string(stored)
		if k > 0 {
			previous[k] = answers[k-1]
		}
		answered.Text = &texts[k]
		part := roundTripAnswerPart(answered)
		if part.Hash == parts.liveSum {
			t.Fatalf("answer %d of ask %s repeats the answer it replaces", from+k, askID)
		}
		block, takenBack := parts.removed[part.Hash]
		if takenBack {
			delete(parts.removed, part.Hash)
		} else {
			block, parts.counter = "b"+strconv.Itoa(parts.counter), parts.counter+1
		}
		blocks[k], replaced[k], sums[k], excerpts[k] = block, parts.live, part.Hash, roundTripExcerpt(part.Text)
		textBlocks, textRevisions = append(textBlocks, block, parts.live), append(textRevisions, revision+k+1, revision+k+1)
		blockTexts = append(blockTexts, &part.Text, nil)
		parts.removed[parts.liveSum] = parts.live
		parts.live, parts.liveSum = block, part.Hash
		trees = append(trees, texttrees.ModeText{Mode: texttrees.ModeOfKind("ask"), Text: texts[k]})
	}
	batch := &pgx.Batch{}
	batch.Queue(events, sourceEvent, ids, seqs, ats, answers, previous)
	for k := range count {
		batch.Queue(`update asks set answer = $2::jsonb where id = $1::uuid`, askID, answers[k])
		batch.Queue(`update ask_blocks set position = null, removed_at = $3 where ask_id = $1::uuid and block_id = $2`, askID, replaced[k], ats[k])
		batch.Queue(written, askID, replaced[0], blocks[k], parts.position, sums[k], excerpts[k], ats[k], revision+k+1)
	}
	batch.Queue(`
		insert into ask_block_texts (ask_id, block_id, revision, text)
		select $1::uuid, c.block, c.revision, c.text from unnest($2::text[], $3::int[], $4::text[]) as c(block, revision, text)`,
		askID, textBlocks, textRevisions, blockTexts)
	batch.Queue(tuples, sourceEvent, ats, ids, texts, atTexts)
	queueRoundTripAskState(batch, askID, revision+count, parts.counter)
	sendRoundTripChain(t, tx, batch, "the answers of ask "+askID)
	roundTripSettleOwner(t, tx, "issue_key="+issueKey)
	roundTripSettleOwed(t, tx, "ask", []string{askID})
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the answers of ask %s: %v", askID, err)
	}
	storeRoundTripTrees(t, database, trees)
}

type roundTripAnswerParts struct {
	live, liveSum string
	position      int
	removed       map[string]string
	counter       int
}

func readRoundTripAnswerParts(t *testing.T, tx pgx.Tx, askID string, nextBlock int, answered itemblocks.Block) roundTripAnswerParts {
	t.Helper()
	rows, err := tx.Query(t.Context(), `
		select block_id, type, text_sha256, excerpt, coalesce(position, -1) from ask_blocks where ask_id = $1::uuid
		order by position nulls last, removed_at desc, length(block_id), block_id`, askID)
	if err != nil {
		t.Fatalf("read the parts of ask %s: %v", askID, err)
	}
	parts := roundTripAnswerParts{removed: map[string]string{}, counter: nextBlock}
	var id, kind, sum, excerpt, liveExcerpt string
	var position int
	if _, err := pgx.ForEachRow(rows, []any{&id, &kind, &sum, &excerpt, &position}, func() error {
		if digits, numbered := strings.CutPrefix(id, "b"); numbered {
			if number, err := strconv.Atoi(digits); err == nil && number >= parts.counter {
				parts.counter = number + 1
			}
		}
		switch {
		case position < 0:
			if _, held := parts.removed[sum]; !held {
				parts.removed[sum] = id
			}
		case kind == refs.AskAnswerPart:
			parts.live, parts.liveSum, parts.position, liveExcerpt = id, sum, position, excerpt
		}
		return nil
	}); err != nil {
		t.Fatalf("read the parts of ask %s: %v", askID, err)
	}
	if parts.liveSum != answered.Hash || liveExcerpt != roundTripExcerpt(answered.Text) {
		t.Fatalf("ask %s holds the answer part %s %q, refs.AskParts makes %s %q of its answer", askID, parts.liveSum, liveExcerpt, answered.Hash, roundTripExcerpt(answered.Text))
	}
	return parts
}

func roundTripExcerpt(part string) string {
	return refs.BlockExcerpt(part, text.Origins{})
}

func queueRoundTripAskState(batch *pgx.Batch, askID string, revision, nextBlock int) {
	batch.Queue(`
		update ask_block_state s
		set revision = $2, next_block = coalesce(nullif($3::int, 0), s.next_block), owed_at = null,
		    body_sha256 = (
		      select encode(sha256(convert_to(string_agg(b.text_sha256, E'\n' order by b.position), 'UTF8')), 'hex')
		      from ask_blocks b where b.ask_id = s.ask_id and b.position is not null)
		where s.ask_id = $1::uuid`, askID, revision, nextBlock)
}

func sendRoundTripChain(t *testing.T, tx pgx.Tx, batch *pgx.Batch, what string) {
	t.Helper()
	results := tx.SendBatch(t.Context(), batch)
	for i := range batch.Len() {
		tag, err := results.Exec()
		if err == nil && tag.RowsAffected() == 0 {
			err = fmt.Errorf("%.80s changed no row", batch.QueuedQueries[i].SQL)
		}
		if err != nil {
			_ = results.Close()
			t.Fatalf("write %s, statement %d: %v", what, i+1, err)
		}
	}
	if err := results.Close(); err != nil {
		t.Fatalf("write %s: %v", what, err)
	}
}

func roundTripAnswerPart(answer model.AskAnswer) itemblocks.Block {
	parts := refs.AskParts(model.Ask{Answer: &answer})
	return parts[len(parts)-1]
}
