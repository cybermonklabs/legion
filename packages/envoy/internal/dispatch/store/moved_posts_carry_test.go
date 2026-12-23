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

// movedPairsCopiedLater are the pairs the migrations do not carry: the moved posts' windows are
// carried by the background vector copy (docs.CopyMovedEmbeddings), so their pair is compared once
// that copy has run here to its end.
var movedPairsCopiedLater = []string{"embeddings"}

// movedCopyRuns bounds the runs of the vector copy the carry test makes before it gives up: each
// run copies for its time budget, and the seeded shapes hold a few dozen windows at most.
const movedCopyRuns = 100

// TestEachMessageShapeIsCarriedIntoItsComment writes one post of each shape a base build stores as
// a message (storetest.SeedMessageShapes) into a database migrated through the base's newest
// migration, applies this release's migrations as the next boot does, and compares each pair of
// storetest.MovedPairs row by row and column by column by its rule, naming the shape, the table
// and the column of each difference, and each comment-side table or column the catalog lacks; the
// moved posts' windows it compares once the vector copy has run until embeddings_copy.done.
// Production change that fails it: a migration of this release, or the vector copy, that leaves a
// moved post, or a row that names one, without its comment-side twin, or writes a twin whose
// column breaks its rule.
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

	catalog := readMovedCatalog(t, database)
	var later []storetest.MovedPair
	for _, pair := range storetest.MovedPairs {
		if slices.Contains(movedPairsCopiedLater, pair.MessageTable) {
			later = append(later, pair)
			continue
		}
		compareMovedPair(t, ctx, database, catalog, pair, shapes)
	}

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
func compareMovedPairOn(t *testing.T, ctx context.Context, q movedQuerier, catalog map[string]map[string]bool,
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
			key                []string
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
		keyColumns, values = strings.Join(pair.MessageKey, ", "), strings.Join(key, ", ")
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
func movedShapeOf(shapes storetest.MessageShapes, key []string, values ...[]*string) string {
	texts := slices.Clone(key)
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
