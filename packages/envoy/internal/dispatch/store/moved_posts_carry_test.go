package store_test

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// movedPairsCopiedLater are the pairs the copy (store.CopyMovedPosts) does not carry: the moved
// posts' windows are carried by the background vector copy (docs.CopyMovedEmbeddings), so their
// pair is compared once that copy has run here to its end.
var movedPairsCopiedLater = []string{"embeddings"}

// movedCopyRuns bounds the runs of the vector copy the carry test makes before it gives up: each
// run copies for its time budget, and the seeded shapes hold a few dozen windows at most.
const movedCopyRuns = 100

// TestEachMessageShapeIsCarriedIntoItsComment writes one post of each shape a base build stores as
// a message (storetest.SeedMessageShapes) into a database migrated through the base's newest
// migration, applies this release's migrations and runs the copy (store.CopyMovedPosts) as the
// next release does, and compares each pair of storetest.MovedPairs row by row and column by
// column by its rule, naming the shape, the table and the column of each difference, and each
// comment-side table or column the catalog lacks; the moved posts' windows it compares once the
// vector copy has run until embeddings_copy.done. Each direct post (no issue) then holds its
// reference queue rows on the comment side alone (refs_grammar_owed, refs_forms_owed, and
// block_grammar_owed where its body holds a block ref), since main queues a message's references
// only on an issue; so does a direct post the base writes after the copy, which the mirror carries.
// The one-source queues of a direct post are owed on the comment side alone too: the base's seed
// owes its comment, and a settle of its forms row relays into refs_one_source_owed, also under the
// mirroring guard, as a mirrored or copied write of it owes (20261224170105).
// Production changes that fail it: a migration of this release, the copy, or the vector copy, that
// leaves a moved post, or a row that names one, without its comment-side twin, or writes a twin
// whose column breaks its rule; queue owes that return under the guard for every comment, so a
// direct post's comment owes no reference queue; and a relay that returns under the guard for every
// comment, or a mirror that pairs a direct post's one-source rows.
func TestEachMessageShapeIsCarriedIntoItsComment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := store.OpenMigratedTestStoreForTest(t, storetest.MovedPostsBaseMigration)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('MOVED', 'Moved posts', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('MOVED-1', 'MOVED', 1, 'Moved posts', '{"kind":"user","id":"alice"}', 'U0001')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("write the issue the shapes are posted on: %v", err)
		}
	}
	shapes := storetest.SeedMessageShapes(t, database, storetest.MessageShapesOn{
		IssueKey: "MOVED-1",
		Login:    "alice",
		Sessions: [3]string{"s-moved-one", "s-moved-two", "s-moved-gone"},
		Role:     "moved-role",
	})
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply this release's migrations over the seeded shapes: %v", err)
	}
	storetest.CopyMovedPosts(t, database)

	catalog := readMovedCatalog(t, database)
	var later []storetest.MovedPair
	for _, pair := range storetest.MovedPairs {
		if slices.Contains(movedPairsCopiedLater, pair.MessageTable) {
			later = append(later, pair)
			continue
		}
		compareMovedPair(t, ctx, database, catalog, pair, shapes)
	}

	directQueues := func(what string, ids ...string) {
		t.Helper()
		for _, id := range ids {
			blockRef := queryOne[bool](t, ctx, database, "whether "+what+" cites a block", `select body like '%#b-%' from messages where id = $1`, id)
			for _, queue := range []string{"refs_grammar_owed", "refs_forms_owed", "block_grammar_owed"} {
				comment := queryOne[bool](t, ctx, database, "the comment-side row of "+queue,
					`select exists (select from `+queue+` where kind = 'comment' and id = $1)`, id)
				message := queryOne[bool](t, ctx, database, "the message-side row of "+queue,
					`select exists (select from `+queue+` where kind = 'message' and id = $1)`, id)
				if want := queue != "block_grammar_owed" || blockRef; comment != want || message {
					t.Errorf("%s %s: %s holds a comment-side row %t and a message-side row %t, want %t and false", what, id, queue, comment, message, want)
				}
			}
		}
	}
	// directOneSource makes, for each direct post of ids, the writes that owe its one-source queues
	// on the comment side: the settle of its comment's refs_forms_owed row under the mirroring
	// guard, which relays into refs_one_source_owed, and the base's seed of its comment into
	// refs_one_source_seed_owed. Each queue then holds the post's comment row and no message row.
	directOneSource := func(what string, ids ...string) {
		t.Helper()
		for _, id := range ids {
			execUnderTheGuard(t, ctx, database, guardedStatement{"settle the forms row of " + what + " " + id,
				`delete from refs_forms_owed where kind = 'comment' and id = $1`, []any{id}})
			if _, err := database.Pool.Exec(ctx, `insert into refs_one_source_seed_owed (kind, id) values ('comment', $1) on conflict do nothing`, id); err != nil {
				t.Fatalf("the base's seed of %s %s: %v", what, id, err)
			}
			for _, queue := range []string{"refs_one_source_owed", "refs_one_source_seed_owed"} {
				comment := queryOne[bool](t, ctx, database, "the comment-side row of "+queue,
					`select exists (select from `+queue+` where kind = 'comment' and id = $1)`, id)
				message := queryOne[bool](t, ctx, database, "the message-side row of "+queue,
					`select exists (select from `+queue+` where kind = 'message' and id = $1)`, id)
				if !comment || message {
					t.Errorf("%s %s: %s holds a comment-side row %t and a message-side row %t, want true and false", what, id, queue, comment, message)
				}
			}
		}
	}
	direct := queryOne[[]string](t, ctx, database, "the direct posts",
		`select coalesce(array_agg(id::text order by id), '{}') from messages where issue_key is null`)
	if len(direct) == 0 {
		t.Fatal("the shapes hold no direct post, so nothing shows where its reference queues are owed")
	}
	directQueues("the copied direct post", direct...)
	directOneSource("the copied direct post", direct...)

	for runs := 1; ; runs++ {
		done, err := docs.CopyMovedEmbeddings(ctx, database.Pool)
		if err != nil {
			t.Fatalf("copy the moved posts' windows: %v", err)
		}
		if done {
			break
		}
		if runs == movedCopyRuns {
			t.Fatalf("the copy of the moved posts' windows is not done after %d runs", movedCopyRuns)
		}
	}
	for _, pair := range later {
		compareMovedPair(t, ctx, database, catalog, pair, shapes)
	}
	written := queryOne[string](t, ctx, database, "the direct post the base writes after the copy", `
		insert into messages (author, body, target)
		values ('{"kind":"user","id":"alice"}', 'After the copy, see dispatch://MOVED-1/message/'||$1||'#b-1.', 'session:s-moved-one')
		returning id::text`, direct[0])
	directQueues("the direct post written after the copy", written)
	directOneSource("the direct post written after the copy", written)
}

// movedCheck is one compared column of a pair: the condition that holds where its two sides are
// equal by its rule, and each side's value as text for the failure.
type movedCheck struct {
	column storetest.MovedColumn
	holds  string
}

// compareMovedPair compares pair's rows on database: each message-side row with its comment-side
// twin, each twin with no message-side row, and each column of the pair the catalog holds by its
// rule. A comment-side row with no message-side row passes only for a pair whose delete no trigger
// carries (storetest.MovedPair.UncarriedDelete). It names each comment-side table or column the
// catalog lacks, and compares no row of a pair whose comment side's rows or keys read one.
func compareMovedPair(t *testing.T, ctx context.Context, database *store.Store, catalog map[string]map[string]bool,
	pair storetest.MovedPair, shapes storetest.MessageShapes) {
	t.Helper()
	compareMovedPairOn(t, ctx, database.Pool, catalog, pair, shapes)
}

// movedQuerier is a pool or a transaction a pair's rows are read through.
type movedQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// compareMovedPairOn is compareMovedPair reading through q, so a test compares the rows a still
// open transaction sees.
func compareMovedPairOn(t testing.TB, ctx context.Context, q movedQuerier, catalog map[string]map[string]bool,
	pair storetest.MovedPair, shapes storetest.MessageShapes) {
	t.Helper()
	columns, ok := catalog[pair.CommentTable]
	if !ok {
		t.Errorf("%s: the catalog holds no table %s, so no shape's rows are carried into it", pair.Name(), pair.CommentTable)
		return
	}
	var missing []string
	for _, column := range movedSides(pair)[1].columns {
		if !columns[column] {
			missing = append(missing, column)
			t.Errorf("%s: the catalog holds no column %s.%s, so no shape's value is carried into it", pair.Name(), pair.CommentTable, column)
		}
	}
	reads := func(sql string) bool {
		return slices.ContainsFunc(missing, func(column string) bool {
			return regexp.MustCompile(`\b` + column + `\b`).MatchString(sql)
		})
	}
	if reads(pair.Rows.Comment) || slices.ContainsFunc(pair.CommentKey, reads) {
		return
	}

	var checks []movedCheck
	for _, column := range pair.Columns {
		if column.Rule.IsExcluded() || slices.Contains(missing, column.CommentColumn) {
			continue
		}
		holds := column.Rule.Holds
		if column.Rule.IsSame() {
			message, comment := "m."+column.MessageColumn, "c."+column.CommentColumn
			if value, ok := pair.Defaults[pair.MessageTable+"."+column.MessageColumn]; ok {
				comment = "coalesce(" + comment + ", " + value + ")"
			}
			if value, ok := pair.Defaults[pair.CommentTable+"."+column.CommentColumn]; ok {
				message = "coalesce(" + message + ", " + value + ")"
			}
			holds = message + " is not distinct from " + comment
		}
		checks = append(checks, movedCheck{column: column, holds: holds})
	}

	selected := []string{"coalesce(m.moved_key, c.moved_key)", "m.moved_key is not null", "c.moved_key is not null"}
	for _, check := range checks {
		selected = append(selected,
			"case when m.moved_key is null or c.moved_key is null then true else coalesce(("+check.holds+"), false) end",
			movedValue("m", check.column.MessageColumn), movedValue("c", check.column.CommentColumn))
	}
	query := fmt.Sprintf(`
		select %s
		from (select %s.*, array[%s]::text[] as moved_key from %[2]s where %[4]s) m
		full join (select %[5]s.*, array[%[6]s]::text[] as moved_key from %[5]s where %[7]s) c on c.moved_key = m.moved_key
		order by 1`,
		strings.Join(selected, ", "),
		pair.MessageTable, movedKeyText(pair.MessageKey), pair.Rows.Message,
		pair.CommentTable, movedKeyText(pair.CommentKey), pair.Rows.Comment)
	rows, err := q.Query(ctx, query)
	if err != nil {
		t.Errorf("%s: compare the pair's rows: %v", pair.Name(), err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var (
			key                []*string
			message, comment   bool
			equal              = make([]bool, len(checks))
			messageValues      = make([]*string, len(checks))
			commentValues      = make([]*string, len(checks))
			destinations       = []any{&key, &message, &comment}
			keyColumns, values string
		)
		for index := range checks {
			destinations = append(destinations, &equal[index], &messageValues[index], &commentValues[index])
		}
		if err := rows.Scan(destinations...); err != nil {
			t.Errorf("%s: read a compared row: %v", pair.Name(), err)
			return
		}
		keyTexts := make([]string, len(key))
		for index, value := range key {
			keyTexts[index] = movedText(value)
		}
		keyColumns, values = strings.Join(pair.MessageKey, ", "), strings.Join(keyTexts, ", ")
		shape := movedShapeOf(shapes, key, messageValues, commentValues)
		switch {
		case !comment:
			t.Errorf("%s: %s: %s has no twin of the %s row keyed (%s) = (%s)", shape, pair.Name(), pair.CommentTable, pair.MessageTable, keyColumns, values)
			continue
		case !message && pair.UncarriedDelete != "":
			continue
		case !message:
			t.Errorf("%s: %s: %s holds a row keyed (%s) = (%s) that no %s row is the twin of", shape, pair.Name(), pair.CommentTable,
				strings.Join(pair.CommentKey, ", "), values, pair.MessageTable)
			continue
		}
		for index, check := range checks {
			if equal[index] {
				continue
			}
			t.Errorf("%s: %s: %s.%s of the row keyed (%s) = (%s) is %s where the message side's %s is %s, which breaks its rule (%s)",
				shape, pair.Name(), pair.CommentTable, check.column.CommentColumn, keyColumns, values, movedText(commentValues[index]),
				cmp.Or(check.column.MessageColumn, "row"), movedText(messageValues[index]), movedRuleText(check.column.Rule))
		}
	}
	if err := rows.Err(); err != nil {
		t.Errorf("%s: compare the pair's rows: %v", pair.Name(), err)
	}
}

// movedKeyText is the list of a side's key expressions, each as text, for its moved_key array.
func movedKeyText(keys []string) string {
	texts := make([]string, len(keys))
	for index, key := range keys {
		texts[index] = "(" + key + ")::text"
	}
	return strings.Join(texts, ", ")
}

// movedValue is the text of column on the side alias, or null where the side has no such column.
func movedValue(alias, column string) string {
	if column == "" {
		return "null::text"
	}
	return alias + "." + column + "::text"
}

// movedShapeOf is the shape of the seeded message a compared row names in its key or its values,
// or a note that it names none.
func movedShapeOf(shapes storetest.MessageShapes, key []*string, values ...[]*string) string {
	texts := make([]string, 0, len(key))
	for _, value := range key {
		if value != nil {
			texts = append(texts, *value)
		}
	}
	for _, side := range values {
		for _, value := range side {
			if value != nil {
				texts = append(texts, *value)
			}
		}
	}
	for _, id := range shapes.IDs() {
		for _, text := range texts {
			if strings.Contains(text, id) {
				shape, _ := shapes.ShapeOf(id)
				return string(shape)
			}
		}
	}
	return "a row of no seeded shape"
}

func movedText(value *string) string {
	if value == nil {
		return "null"
	}
	return fmt.Sprintf("%q", *value)
}

func movedRuleText(rule storetest.MovedRule) string {
	if rule.IsDerived() {
		return "derived by " + rule.Function
	}
	return "the same value"
}

type movedComparisonFailures struct {
	testing.TB
	messages []string
}

func (f *movedComparisonFailures) Errorf(format string, args ...any) {
	f.messages = append(f.messages, fmt.Sprintf(format, args...))
}

func TestTheFullDeliveryComparisonRejectsMissingAndExchangedAddresses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, shapes := movedPostsBeforeTheCopy(t)
	storetest.CopyMovedPosts(t, database)
	id := shapes[storetest.ShapeTargetedAttempts][0]
	execUnderTheGuard(t, ctx, database,
		guardedStatement{"inject independent originating addresses", `set local session_replication_role = replica`, nil},
		guardedStatement{"replace the message attempts with identical payloads", `
			delete from message_deliveries where message_id = $1`, []any{id}},
		guardedStatement{"replace the comment attempts with identical payloads", `
			delete from comment_deliveries where comment_id = $1`, []any{id}},
		guardedStatement{"record the originating legacy addresses", `
			insert into message_deliveries
			(message_id, attempt, comment_target, comment_attempt, delivery, session_id, state, created_at)
			values ($1, 7, 'role:historical', 1, 'steer', 'same-session', 'sent', '2001-01-01'),
			       ($1, 8, 'session:s-moved-two', 1, 'steer', 'same-session', 'sent', '2001-01-01')`, []any{id}},
		guardedStatement{"record the originating comment addresses", `
			insert into comment_deliveries
			(comment_id, target, attempt, post_attempt, delivery, session_id, state, created_at)
			values ($1, 'role:historical', 1, 7, 'steer', 'same-session', 'sent', '2001-01-01'),
			       ($1, 'session:s-moved-two', 1, 8, 'steer', 'same-session', 'sent', '2001-01-01')`, []any{id}},
		guardedStatement{"change current target presentation", `
			update messages set target = 'session:s-moved-two' where id = $1`, []any{id}},
	)
	catalog := readMovedCatalog(t, database)
	var pair storetest.MovedPair
	for _, candidate := range storetest.MovedPairs {
		if candidate.MessageTable == "message_deliveries" {
			pair = candidate
			break
		}
	}
	if pair.MessageTable == "" {
		t.Fatal("the comparison catalog has no delivery pair")
	}
	origin := queryOne[string](t, ctx, database, "the originating addresses retained by the proof", `
		select string_agg(target || ':' || attempt || '=' || post_attempt, ',' order by post_attempt)
		from comment_deliveries where comment_id = $1`, id)
	if want := "role:historical:1=7,session:s-moved-two:1=8"; origin != want {
		t.Fatalf("originating addresses = %q, want %q", origin, want)
	}
	baseline := &movedComparisonFailures{TB: t}
	compareMovedPairOn(baseline, ctx, database.Pool, catalog, pair, shapes)
	if len(baseline.messages) != 0 {
		t.Fatalf("independently witnessed identical-payload attempts did not compare equal: %s", strings.Join(baseline.messages, "\n"))
	}

	for _, damage := range []struct {
		name string
		sql  []string
	}{
		{"missing alias", []string{`update comment_deliveries set post_attempt = null where comment_id = $1 and post_attempt = 7`}},
		{"missing message twin", []string{`delete from message_deliveries where message_id = $1 and attempt = 7`}},
		{"missing comment twin", []string{`delete from comment_deliveries where comment_id = $1 and post_attempt = 7`}},
		{"missing witness", []string{`update message_deliveries set comment_target = null, comment_attempt = null where message_id = $1 and attempt = 7`}},
		{"extra unmapped moved attempt", []string{`insert into comment_deliveries (comment_id, target, attempt, delivery, state)
			values ($1, 'role:extra-unmapped', 1, 'steer', 'sent')`}},
		{"moved comment attempt without message post", []string{
			`insert into comments (id, issue_key, author, body, moved)
				select '00000000-0000-4000-8000-000000000099', issue_key, author, 'Moved without message.', true
				from comments where id = $1`,
			`insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, state)
				select '00000000-0000-4000-8000-000000000099', 'role:orphan', 1, 1, 'steer', 'sent'
				from comments where id = $1`,
		}},
		{"exchanged identical payloads", []string{
			`update message_deliveries set comment_target = 'role:temporary-exchange' where message_id = $1 and attempt = 7`,
			`update message_deliveries set comment_target = 'role:historical' where message_id = $1 and attempt = 8`,
			`update message_deliveries set comment_target = 'session:s-moved-two' where message_id = $1 and attempt = 7`,
		}},
	} {
		t.Run(damage.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin injected %s: %v", damage.name, err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
				t.Fatalf("permit injected storage damage: %v", err)
			}
			for _, statement := range damage.sql {
				if _, err := tx.Exec(ctx, statement, id); err != nil {
					t.Fatalf("inject %s: %v", damage.name, err)
				}
			}
			failures := &movedComparisonFailures{TB: t}
			compareMovedPairOn(failures, ctx, tx, catalog, pair, shapes)
			if len(failures.messages) == 0 {
				t.Errorf("full comparison accepted %s while retaining originating addresses %s", damage.name, origin)
			}
			for _, failure := range failures.messages {
				if strings.Contains(failure, "read a compared row") || strings.Contains(failure, "compare the pair's rows:") {
					t.Errorf("comparison failed to inspect %s: %s", damage.name, failure)
				}
			}
		})
	}
}
