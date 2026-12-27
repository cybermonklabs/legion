package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type backlinkFixture struct {
	database     *store.Store
	manyArms     string
	heldOnce     string
	heldTwice    string
	removedBlock string
	askPart      string
	commentBlock string
}

func newBacklinkFixture(t *testing.T) backlinkFixture {
	t.Helper()
	database := storetest.Open(t)
	seeded := refstest.SeedBacklinks(t, database)
	return backlinkFixture{
		database:     database,
		manyArms:     seeded.ManyArms,
		heldOnce:     seeded.HeldOnce,
		heldTwice:    seeded.HeldTwice,
		removedBlock: seeded.RemovedBlock,
		askPart:      seeded.AskPart,
		commentBlock: seeded.CommentBlock,
	}
}

func execFixture(t *testing.T, tx pgx.Tx, what, statement string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func viewBacklinkTargets(t *testing.T, q store.Queryer, toKind string) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), `select distinct to_id from graph_edges where to_kind = $1 order by to_id`, toKind)
	if err != nil {
		t.Fatalf("read the %s nodes the view points at: %v", toKind, err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan a %s node the view points at: %v", toKind, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the %s nodes the view points at: %v", toKind, err)
	}
	if len(ids) == 0 {
		t.Fatalf("no arm of the view points at a %s node: the fixture leaves that kind's arms empty", toKind)
	}
	return append(ids, "nothing-points-at-this")
}

func backlinkExclusionCases(toKind string) [][]string {
	cases := [][]string{nil, {"mentions"}}
	for _, arm := range backlinkArms[toKind] {
		if !slices.ContainsFunc(cases, func(kinds []string) bool { return slices.Equal(kinds, []string{arm.kind}) }) {
			cases = append(cases, []string{arm.kind})
		}
	}
	if toKind == "ask" {
		cases = append(cases, AskBacklinkExclusions)
	}
	return cases
}

func TestBacklinkCountsReadArmByArmAgreeWithTheView(t *testing.T) {
	t.Parallel()
	fixture := newBacklinkFixture(t)
	ctx := context.Background()
	pool := fixture.database.Pool

	var arms int
	if err := pool.QueryRow(ctx, `
		select count(*) from (
			select distinct g.from_kind, g.kind from graph_edges g where g.to_kind = 'issue' and g.to_id = $1
		) pair
	`, fixture.manyArms).Scan(&arms); err != nil {
		t.Fatalf("count the arms pointing at %s: %v", fixture.manyArms, err)
	}
	if arms < 3 {
		t.Fatalf("%s is pointed at through %d (from_kind, kind) pairs; want at least 3, so a dropped arm changes its count", fixture.manyArms, arms)
	}

	for _, toKind := range nodeKinds {
		t.Run(toKind, func(t *testing.T) {
			t.Parallel()
			ids := viewBacklinkTargets(t, pool, toKind)
			switch toKind {
			case "issue":
				ids = append(ids, fixture.removedBlock)
			case "comment_block":
				ids = append(ids, fixture.askPart)
			case "ask_block":
				ids = append(ids, fixture.commentBlock)
			}
			for _, exclusions := range backlinkExclusionCases(toKind) {
				counts, err := BacklinkCounts(ctx, pool, model.Actor{}, toKind, ids, exclusions)
				if err != nil {
					t.Fatalf("count %s backlinks excluding %v: %v", toKind, exclusions, err)
				}
				want := refstest.ViewBacklinkCounts(t, pool, "graph_edges", toKind, ids, nodeKinds, exclusions)
				if !maps.Equal(counts, want) {
					t.Errorf("%s backlink counts excluding %v = %v; the view says %v", toKind, exclusions, counts, want)
				}
				if _, ok := counts[fixture.removedBlock]; ok {
					t.Errorf("%s backlink counts excluding %v count %s, whose only citation is held by a removed block: %v",
						toKind, exclusions, fixture.removedBlock, counts)
				}
			}
		})
	}

	counts, err := BacklinkCounts(ctx, pool, model.Actor{}, "issue", []string{fixture.heldOnce, fixture.heldTwice, fixture.removedBlock}, nil)
	if err != nil {
		t.Fatalf("count the block-held issues' backlinks: %v", err)
	}
	want := map[string]int{fixture.heldOnce: 1, fixture.heldTwice: 2}
	if !maps.Equal(counts, want) {
		t.Errorf("block-held issue backlink counts = %v; want %v: each link counted once where a current block holds it, and none for the removed block", counts, want)
	}
}

func TestBacklinkCountsRefuseANodeKindWithNoDeclaredArms(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := BacklinkCounts(ctx, database.Pool, model.Actor{}, "pull_request", []string{"x"}, nil); err == nil {
		t.Fatal("counting the backlinks of a node kind with no declared arms answered without an error")
	}
	for _, kind := range nodeKinds {
		if _, ok := backlinkArms[kind]; !ok {
			t.Errorf("nodeRegistry resolves %q but backlinkArms declares no arms for it, so every count of that kind is refused", kind)
		}
	}
}

var planSettings = []string{
	"set local enable_seqscan = off",
	"set local enable_hashjoin = off",
	"set local enable_mergejoin = off",
}

func TestBacklinkCountStatementReadsEveryArmThroughAnIndex(t *testing.T) {
	t.Parallel()
	fixture := newBacklinkFixture(t)
	ctx := context.Background()

	for _, toKind := range nodeKinds {
		t.Run(toKind, func(t *testing.T) {
			t.Parallel()
			connection, err := fixture.database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("acquire a connection for the plans: %v", err)
			}
			defer connection.Release()

			firstKeys := explaintest.NewIndexKeys(fixture.database.Pool)
			ids := viewBacklinkTargets(t, fixture.database.Pool, toKind)
			for exclusionCase, exclusions := range backlinkExclusionCases(toKind) {
				for shapeIndex, shape := range backlinkAddressShapes(ids) {
					statement, ok := backlinkCountSQL(toKind, exclusions, shape.one)
					if !ok {
						t.Fatalf("no arms declared for %s, the kind nodeRegistry resolves", toKind)
					}
					seen := VisibilityArg(model.Actor{})
					args := []any{shape.addresses, nodeKinds, seen}
					types := []string{shape.sqlType, "text[]", "jsonb"}
					literals := []string{shape.literal, textArrayLiteral(nodeKinds), "null"}
					if len(exclusions) > 0 {
						args = append(args, exclusions)
						types = append(types, "text[]")
						literals = append(literals, textArrayLiteral(exclusions))
					}
					name := fmt.Sprintf("backlink_count_%s_%d_%d", toKind, exclusionCase, shapeIndex)
					for mode, plan := range map[string]json.RawMessage{
						"custom": customPlan(t, connection, statement, args),
						"generic": explaintest.GenericPlan(t, ctx, connection, name, statement,
							types, literals, planSettings...),
					} {
						if unkeyed := explaintest.ScansWithoutIndexCond(t, plan); len(unkeyed) > 0 {
							t.Errorf("the %s backlink count over %s excluding %v reads %s under its %s plan, which no index serves:\n%s",
								toKind, shape.name, exclusions, strings.Join(unkeyed, ", "), mode, plan)
						}
						subject := fmt.Sprintf("the %s backlink count over %s excluding %v under its %s plan", toKind, shape.name, exclusions, mode)
						firstKeys.RequireIndexKeyed(t, plan, explaintest.AnyIndex, subject, explaintest.CondOptional)
						requireNoSortForEachRow(t, plan, subject)
						if atMain, ok := refstest.Main16d6d3e2BacklinkCountSQL(toKind, exclusions, shape.one); ok {
							var control json.RawMessage
							if mode == "generic" {
								control = explaintest.GenericPlan(t, ctx, connection, "main_16d6d3e2_"+name, atMain,
									types, literals, planSettings...)
							} else {
								control = customPlan(t, connection, atMain, args)
							}
							explaintest.RequireControlFails(t, "main's statement at 16d6d3e2 for "+subject, "the control",
								"an arm that sorts each row's history from one that does not", control,
								func(tb testing.TB) { requireNoSortForEachRow(tb, control, "main's statement at 16d6d3e2 for "+subject) })
						}
					}
				}
			}
		})
	}
}

func requireNoSortForEachRow(t testing.TB, plan json.RawMessage, subject string) {
	t.Helper()
	for _, node := range explaintest.Nodes(t, plan) {
		if (node.Type == "Sort" || node.Type == "Incremental Sort") && strings.HasPrefix(node.Subplan, "SubPlan") {
			t.Errorf("%s sorts for each row a node reads, in %s:\n%s", subject, node.Subplan, explaintest.Outline(t, plan))
		}
	}
}

type backlinkAddressShape struct {
	name      string
	one       bool
	addresses any
	sqlType   string
	literal   string
}

func backlinkAddressShapes(ids []string) []backlinkAddressShape {
	return []backlinkAddressShape{
		{name: "every address", addresses: ids, sqlType: "text[]", literal: textArrayLiteral(ids)},
		{name: "one address", one: true, addresses: ids[0], sqlType: "text",
			literal: `'` + strings.ReplaceAll(ids[0], `'`, `''`) + `'::text`},
	}
}

func customPlan(t *testing.T, connection *pgxpool.Conn, statement string, args []any) json.RawMessage {
	t.Helper()
	ctx := context.Background()
	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the custom plan's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, setting := range planSettings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+statement, args...).Scan(&raw); err != nil {
		t.Fatalf("explain the backlink count: %v", err)
	}
	return explaintest.OnePlan(t, raw)
}

func textArrayLiteral(values []string) string {
	elements := make([]string, 0, len(values))
	for _, value := range values {
		escaped := strings.ReplaceAll(value, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		elements = append(elements, `"`+escaped+`"`)
	}
	return `'` + strings.ReplaceAll(`{`+strings.Join(elements, ",")+`}`, `'`, `''`) + `'::text[]`
}

type graphViewArm struct {
	table    string
	fromKind string
	kind     string
	toKind   string
}

func (a graphViewArm) String() string {
	return fmt.Sprintf("from %s: from_kind=%q kind=%q to_kind=%q", a.table, a.fromKind, a.kind, a.toKind)
}

var graphViewArms = []graphViewArm{
	{table: "refs"},
	{table: "issues", fromKind: "issue", kind: "child_of", toKind: "issue"},
	{table: "issue_links", fromKind: "issue", kind: "blocked_by", toKind: "issue"},
	{table: "artifacts", fromKind: "artifact", kind: "attached_to", toKind: "issue"},
	{table: "asks", fromKind: "ask", kind: "anchored_to", toKind: "artifact"},
	{table: "comments", fromKind: "comment", kind: "anchored_to", toKind: "artifact"},
	{table: "asks", fromKind: "ask", kind: "owned_by", toKind: "artifact"},
	{table: "comments", fromKind: "comment", kind: "owned_by", toKind: "artifact"},
	{table: "comments", fromKind: "comment", kind: "replies_to", toKind: "comment"},
	{table: "comments", fromKind: "comment", kind: "answers", toKind: "comment"},
	{table: "comments", fromKind: "comment", kind: "replies_to", toKind: "ask"},
	{table: "messages", fromKind: "message", kind: "replies_to", toKind: "message"},
	{table: "ask_followers", fromKind: "ask", kind: "followed_by", toKind: "session"},
	{table: "components", fromKind: "component", kind: "part_of", toKind: "component"},
	{table: "component_depends", fromKind: "component", kind: "depends_on", toKind: "component"},
	{table: "issue_component_members", fromKind: "issue", kind: "affects", toKind: "component"},
	{table: "block_refs", fromKind: "block"},
	{table: "graph_tuples"},
	{table: "graph_tuples", fromKind: "lens_block"},
	{table: "document_blocks", fromKind: "block", kind: "part_of", toKind: "artifact"},
	{table: "comment_blocks", fromKind: "comment_block", kind: "part_of", toKind: "comment"},
	{table: "message_blocks", fromKind: "message_block", kind: "part_of", toKind: "message"},
	{table: "ask_blocks", fromKind: "ask_block", kind: "part_of", toKind: "ask"},
	{table: "comment_block_refs", fromKind: "comment_block"},
	{table: "message_block_refs", fromKind: "message_block"},
	{table: "ask_block_refs", fromKind: "ask_block"},
	{table: "comments", fromKind: "comment", kind: "replies_to", toKind: "comment_block"},
	{table: "comments", fromKind: "comment", kind: "replies_to", toKind: "ask_block"},
	{table: "messages", fromKind: "message", kind: "replies_to", toKind: "message_block"},
}

func TestTheGraphViewGainsNoArmTheBacklinkCountDoesNotKnow(t *testing.T) {
	t.Parallel()
	fixture := newBacklinkFixture(t)
	var definition string
	if err := fixture.database.Pool.QueryRow(context.Background(),
		`select pg_get_viewdef('graph_edges'::regclass, true)`).Scan(&definition); err != nil {
		t.Fatalf("read the graph_edges definition: %v", err)
	}

	got := parseGraphViewArms(t, definition)
	gotText, wantText := armTexts(got), armTexts(graphViewArms)
	if !slices.Equal(gotText, wantText) {
		t.Fatalf("graph_edges' arms are not the arms this test knows.\nthe view:\n  %s\nthis test:\n  %s\n"+
			"Declare each new arm in backlinkArms (or, when its to_kind is a column, in mentionBacklinkArms), "+
			"add it to graphViewArms in this test, and fill it in newBacklinkFixture.",
			strings.Join(gotText, "\n  "), strings.Join(wantText, "\n  "))
	}

	var declared, viewed []string
	for kind, arms := range backlinkArms {
		for _, arm := range arms {
			if len(arm.storedFrom) > 0 {
				continue
			}
			declared = append(declared, kind+"/"+arm.kind)
		}
	}
	mentionTables := map[string]bool{}
	for _, arm := range mentionBacklinkArms(backlinkTarget{kind: "issue"}, nil) {
		match := regexp.MustCompile(`\bfrom (\w+)`).FindStringSubmatch(arm)
		if match == nil {
			t.Fatalf("a mention arm names no table: %s", arm)
		}
		mentionTables[match[1]] = false
	}
	for _, arm := range got {
		if arm.toKind != "" {
			viewed = append(viewed, arm.toKind+"/"+arm.kind)
		} else if _, ok := mentionTables[arm.table]; !ok {
			t.Errorf("the view's arm over %s selects its to_kind as a column, but mentionBacklinkArms does not read %s", arm.table, arm.table)
		} else {
			mentionTables[arm.table] = true
		}
		if arm.fromKind != "" && !slices.Contains(nodeKinds, arm.fromKind) {
			t.Errorf("the view's arm over %s writes from_kind %q, which nodeRegistry does not resolve: "+
				"BacklinkCounts filters the source kind on the refs arm alone, which is exact only while every other arm's source kind is one this build reads",
				arm.table, arm.fromKind)
		}
	}
	for table, seen := range mentionTables {
		if !seen {
			t.Errorf("mentionBacklinkArms reads %s, but no arm of the view selects its to_kind as a column from it", table)
		}
	}
	slices.Sort(declared)
	slices.Sort(viewed)
	if !slices.Equal(declared, viewed) {
		t.Errorf("backlinkArms declares %v; the view's literal-kind arms are %v", declared, viewed)
	}
}

func armTexts(arms []graphViewArm) []string {
	texts := make([]string, 0, len(arms))
	for _, arm := range arms {
		texts = append(texts, arm.String())
	}
	slices.Sort(texts)
	return texts
}

func parseGraphViewArms(t *testing.T, definition string) []graphViewArm {
	t.Helper()
<<<<<<< 05a4f6ee
	shared := refstest.ParseGraphViewArms(t, definition)
	arms := make([]graphViewArm, len(shared))
	for index, arm := range shared {
		arms[index] = graphViewArm{table: arm.Table, fromKind: arm.FromKind, kind: arm.Kind, toKind: arm.ToKind}
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	body := strings.TrimSuffix(strings.TrimRight(definition, "\n"), ";")
	var arms []graphViewArm
	for index, text := range strings.Split(body, "\nUNION ALL\n") {
		where := fmt.Sprintf("arm %d of graph_edges", index+1)
		lines := strings.Split(text, "\n")
		if !strings.HasPrefix(lines[0], " SELECT ") {
			t.Fatalf("%s does not open with a SELECT: %q", where, lines[0])
		}
		items := []string{strings.TrimPrefix(lines[0], " SELECT ")}
		table := ""
		for _, line := range lines[1:] {
			if rest, found := strings.CutPrefix(line, "   FROM "); found {
				fields := strings.Fields(rest)
				if len(fields) == 0 {
					t.Fatalf("%s names no relation after its FROM: %q", where, line)
				}
				table = fields[0]
				if table == "(" {
					table = subSelectRelation(t, where, lines)
				}
				break
			}
			if !strings.HasPrefix(line, "    ") {
				t.Fatalf("%s holds a line that is neither a select item nor its FROM: %q", where, line)
			}
			items = append(items, strings.TrimPrefix(line, "    "))
		}
		if table == "" {
			t.Fatalf("%s has no FROM line:\n%s", where, text)
		}
		if len(items) != 7 {
			t.Fatalf("%s selects %d items; want the view's 7, one per column:\n%s", where, len(items), text)
		}
		for position, item := range items {
			last := position == len(items)-1
			if strings.HasSuffix(item, ",") == last {
				t.Fatalf("%s: select item %q is not one item on one line", where, item)
			}
			items[position] = strings.TrimSuffix(item, ",")
		}
		arms = append(arms, graphViewArm{
			table:    table,
			fromKind: armLiteral(t, where, items[0], "from_kind"),
			kind:     armLiteral(t, where, items[2], "kind"),
			toKind:   armLiteral(t, where, items[3], "to_kind"),
		})
=======
	body := strings.TrimSuffix(strings.TrimRight(definition, "\n"), ";")
	var arms []graphViewArm
	for index, text := range strings.Split(body, "\nUNION ALL\n") {
		where := fmt.Sprintf("arm %d of graph_edges", index+1)
		lines := strings.Split(text, "\n")
		if !strings.HasPrefix(lines[0], " SELECT ") {
			t.Fatalf("%s does not open with a SELECT: %q", where, lines[0])
		}
		items := []string{strings.TrimPrefix(lines[0], " SELECT ")}
		table := ""
		for _, line := range lines[1:] {
			if rest, found := strings.CutPrefix(line, "   FROM "); found {
				fields := strings.Fields(rest)
				if len(fields) == 0 {
					t.Fatalf("%s names no relation after its FROM: %q", where, line)
				}
				table = fields[0]
				if table == "(" {
					table = subSelectRelation(t, where, lines)
				}
				break
			}
			if !strings.HasPrefix(line, "    ") {
				t.Fatalf("%s holds a line that is neither a select item nor its FROM: %q", where, line)
			}
			items = append(items, strings.TrimPrefix(line, "    "))
		}
		if table == "" {
			t.Fatalf("%s has no FROM line:\n%s", where, text)
		}
		if len(items) != 8 {
			t.Fatalf("%s selects %d items; want the view's 8, one per column:\n%s", where, len(items), text)
		}
		for position, item := range items {
			last := position == len(items)-1
			if strings.HasSuffix(item, ",") == last {
				t.Fatalf("%s: select item %q is not one item on one line", where, item)
			}
			items[position] = strings.TrimSuffix(item, ",")
		}
		arms = append(arms, graphViewArm{
			table:    table,
			fromKind: armLiteral(t, where, items[0], "from_kind"),
			kind:     armLiteral(t, where, items[2], "kind"),
			toKind:   armLiteral(t, where, items[3], "to_kind"),
		})
>>>>>>> origin/legion/i19-e812
	}
	return arms
}
