package refs

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func everyProjectSeen(string) bool { return true }

// TestTheNewestLinksOfAnIssueAreThoseOfTheWholeRead holds newestWithin to the whole read wherever
// it says that it is done, and newestClosure everywhere, for readers who see different rows and for
// limits that are less than, equal to and more than what the issue has.
func TestTheNewestLinksOfAnIssueAreThoseOfTheWholeRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSummaryStates(t, ctx, database.Pool)
	seedLinksByTime(t, ctx, database.Pool, summaryCensusRows(t, ctx, database.Pool))
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum (analyze) text_links"); err != nil {
		t.Fatal(err)
	}
	q := taggedQueryer{database.Pool}
	var reaches []newestReach
	for _, comments := range []int{3, 12, 32} {
		for _, documents := range []int{2, 100} {
			for _, nodes := range []int{4, 10, 15, 500} {
				for _, linksIn := range []int{10, 1000} {
					reaches = append(reaches, newestReach{comments: comments, documents: documents, linksIn: linksIn, nodes: nodes})
				}
			}
		}
	}
	sizes := []summarySize{{shown: 2, counted: 4}, {shown: 4, counted: 4}, {shown: 9, counted: 9}, {shown: 50, counted: 100}}
	done := map[bool]int{}
	for _, reader := range summaryReaders {
		out, in, err := splitClosure(ctx, q, reader.who, accessIssue, everyProjectSeen, timedClosureLinks)
		if err != nil {
			t.Fatalf("read every link for %s: %v", reader.name, err)
		}
		t.Logf("%s: out %d and %d mentions, in %d and %d", reader.name, len(out.deliberate), len(out.mentions), len(in.deliberate), len(in.mentions))
		if len(out.deliberate) == 0 || len(in.deliberate) == 0 || len(out.mentions) <= 9 || len(in.mentions) <= 9 {
			t.Errorf("%s: an issue with so few links tells no limit from another", reader.name)
		}
		for _, size := range sizes {
			same := func(what string, gotOut, gotIn summaryList) {
				t.Helper()
				for _, side := range []struct {
					name      string
					got, want summaryList
				}{{"out", gotOut, out}, {"in", gotIn, in}} {
					if !reflect.DeepEqual(side.got.deliberate, side.want.deliberate) {
						t.Errorf("%s, %s, %+v: the links on purpose %s are\n%+v\nwant\n%+v", reader.name, what, size, side.name, side.got.deliberate, side.want.deliberate)
					}
					if got, want := side.got.page(0, size.shown), side.want.page(0, size.shown); !slices.EqualFunc(got, want, func(a, b summaryLink) bool { return reflect.DeepEqual(a, b) }) {
						t.Errorf("%s, %s, %+v: the newest mentions %s are\n%+v\nwant\n%+v", reader.name, what, size, side.name, got, want)
					}
					count, more := side.got.count(size.counted)
					if wantCount, wantMore := side.want.count(size.counted); count != wantCount || more != wantMore {
						t.Errorf("%s, %s, %+v: it counts %d mentions %s (more: %t), want %d (%t)", reader.name, what, size, count, side.name, more, wantCount, wantMore)
					}
				}
			}
			for _, reach := range reaches {
				gotOut, gotIn, whole, _, err := newestWithin(ctx, q, reader.who, accessIssue, everyProjectSeen, size, reach)
				if err != nil {
					t.Fatalf("%s: read the newest links within %+v: %v", reader.name, reach, err)
				}
				done[whole]++
				if whole {
					same("read once", gotOut, gotIn)
				}
			}
			gotOut, gotIn, err := newestClosure(ctx, q, reader.who, accessIssue, everyProjectSeen, size)
			if err != nil {
				t.Fatalf("%s: read the newest links: %v", reader.name, err)
			}
			same("read to the end", gotOut, gotIn)
		}
		if t.Failed() {
			return
		}
	}
	t.Logf("the read was done within %d limits and not within %d", done[true], done[false])
	if done[true] < 20 || done[false] < 20 {
		t.Errorf("the limits do not reach both sides of the rule")
	}
}

func seedLinksByTime(t *testing.T, ctx context.Context, pool *store.Pool, targets []linkRow) {
	t.Helper()
	const alice = `'` + decodableAuthor + `'`
	const ids = `-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid`
	kinds, addresses := make([]string, len(targets)), make([]string, len(targets))
	for index, target := range targets {
		kinds[index], addresses[index] = graphstore.StoredLinkKind(target.kind), target.id
	}
	seedInOneTransaction(t, ctx, pool, "texts by age", []struct{ what, statement string }{
		{"the issue's comments", `insert into comments (id, issue_key, author, body, created_at, edited_at)
			select ('c0000000` + ids + `, '` + accessIssue + `', ` + alice + `, 'own', day, case when n % 7 = 0 then day + interval '12 days' end
			from (select n, '2026-06-01T00:00:00Z'::timestamptz - (31 - n) * interval '1 day' as day from generate_series(1, 30) n) c`},
		{"the issue's documents", `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			select ('d0000000` + ids + `, '` + accessIssue + `', 'PUB', 'own-' || n, 'own', 'doc', ` + alice + ` from generate_series(1, 6) n`},
		{"their versions", `insert into artifact_versions (artifact_id, number, authors, created_at)
			select ('d0000000` + ids + `, 1, '[` + decodableAuthor + `]', '2026-06-01T00:00:00Z'::timestamptz - (7 - n) * interval '4 days' from generate_series(1, 6) n`},
		{"the comments elsewhere", `insert into comments (id, issue_key, author, body)
			select ('e0000000` + ids + `, case when n % 3 = 0 then 'PRIV-2' else 'PUB-2' end, ` + alice + `, 'elsewhere' from generate_series(1, 45) n`},
		{"an ask in a document elsewhere", `insert into asks (artifact_id, author, question, block_id, block_artifact_id)
			values ('` + accessPublicProjectDoc + `', ` + alice + `, 'moved here?', 'q', '` + accessPublicProjectDoc + `')`},
		{"two blocks that moved", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'block', 'PUB-2/away#ask', 'moved_to', 'ask', k.id::text, now(), ` + alice + `::jsonb, 0, true from asks k where k.block_id = 'q'
			union all select 'block', 'PUB-2/away#block', 'moved_to', 'block', 'PUB-2/deleted#b1', now(), ` + alice + `::jsonb, 0, true`},
	})
	const chance = `abs(hashtext(s.kind || s.id || t.kind || t.id))`
	onPurpose := slices.DeleteFunc(pmdoc.LinkKinds(), func(kind string) bool { return kind == "mentions" })[0]
	links := func(onPurposeEach string) string {
		return `insert into text_links (from_kind, from_id, created_version, block_id, kind, to_kind, to_id, created_at)
		select s.kind, s.id, case s.kind when 'artifact' then 1 end, case when ` + chance + ` % ` + onPurposeEach + ` = 0 then 'b1' else '' end,
		       case when ` + chance + ` % ` + onPurposeEach + ` = 0 then '` + onPurpose + `' else 'mentions' end,
		       t.kind, t.id, s.latest - (` + chance + ` % 7) * interval '2 days'
		from `
	}
	if _, err := pool.Exec(ctx, links("90")+`(
			select 'comment', c.id, greatest(c.created_at, c.edited_at) from comments c where c.issue_key = $1
			union all select 'artifact', a.id, v.created_at from artifacts a join artifact_versions v on v.artifact_id = a.id where a.issue_key = $1
			union all select 'ask', k.id, k.created_at from asks k where k.issue_key = $1
		) s (kind, id, latest)
		cross join (
			select * from unnest($2::text[], $3::text[])
			union select 'comment', c.id::text from comments c where c.body = 'elsewhere' and c.id < 'e0000000-0000-4000-8000-000000000016'
			union select 'message', c.id::text from comments c where c.body = 'elsewhere' and c.id < 'e0000000-0000-4000-8000-000000000012'
			union values ('artifact', 'PUB-2/deleted'), ('artifact', 'PUB/charter'), ('issue', 'PUB-2')
		) t (kind, id)
		where `+chance+` % 15 = 0 or t.id = 'PUB-2/retired' and s.id = 'c0000000-0000-4000-8000-000000000030' or t.id = 'PUB-2' and s.id = 'c0000000-0000-4000-8000-000000000001'
		on conflict do nothing`, accessIssue, kinds, addresses); err != nil {
		t.Fatalf("link the issue's content to other nodes: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
		select 'comment', c.id, '', 'mentions', 'block', address, c.created_at - interval '2 hours'
		from comments c cross join unnest(array['PUB-2/away#ask', 'PUB-2/away#block']) address where c.issue_key = $1 and (c.id = $2 or c.created_at < '2026-05-04')`, accessIssue, accessPublicComment); err != nil {
		t.Fatalf("name two blocks by the addresses that they moved from: %v", err)
	}
	if _, err := pool.Exec(ctx, links("24")+`(
			select 'comment', c.id, '2026-06-01T00:00:00Z'::timestamptz from comments c where c.body = 'elsewhere'
			union all select 'artifact', a.id, '2026-06-01T00:00:00Z'::timestamptz from artifacts a where a.issue_key is distinct from $1
			union all select 'ask', k.id, '2026-06-01T00:00:00Z'::timestamptz from asks k where k.issue_key is distinct from $1
		) s (kind, id, latest)
		cross join (values ('issue', $1::text), ('artifact', $1 || '/open'), ('block', $1 || '/open#b1'), ('comment', $2),
			('block', 'comment/' || $2 || '#b1'), ('message', $2), ('message_block', 'message/' || $2 || '#b1'), ('ask', $3)) t (kind, id)
		where `+chance+` % 3 = 0
		on conflict do nothing`, accessIssue, accessPublicComment, accessPublicAsk); err != nil {
		t.Fatalf("link other nodes to the issue's content: %v", err)
	}
}

// TestAnOldMentionOfAMovedBlockKeepsItsDocumentAmongTheLinksOut reads an issue that names a block by
// the address that it moved from, in a comment older than every text whose links are read by time.
// The block's document links to the issue, and a node linked both ways stands among the links out.
func TestAnOldMentionOfAMovedBlockKeepsItsDocumentAmongTheLinksOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSummaryStates(t, ctx, database.Pool)
	const alice = `'` + decodableAuthor + `'`
	seedInOneTransaction(t, ctx, database.Pool, "an old mention", []struct{ what, statement string }{
		{"the issue", `insert into issues (key, project_key, number, title, created_by, rank) values ('PUB-21', 'PUB', 21, 'long', ` + alice + `, 'U')`},
		{"its comments and what they mention", `insert into comments (id, issue_key, author, body, created_at)
			select (prefix || '-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, key, ` + alice + `, 'text', now() - n * interval '1 hour'
			from generate_series(1, 250) n cross join (values ('b0000000', 'PUB-21'), ('b1000000', 'PUB-2')) c (prefix, key)`},
		{"the block's move", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('block', 'PUB-2/away#old', 'moved_to', 'block', 'PRIV-1/secret#b1', now(), ` + alice + `, 0, true)`},
		{"the links", `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
			select 'comment', c.id, '', 'mentions', 'comment', replace(c.id::text, 'b0000000', 'b1000000'), c.created_at from comments c where c.issue_key = 'PUB-21'
			union all
			select 'comment', c.id, '', 'mentions', 'block', 'PUB-2/away#old', c.created_at from comments c where c.id = 'b0000000-0000-4000-8000-000000000250'
			union all
			select 'artifact', '` + accessPrivateDocument + `', '', 'mentions', 'issue', 'PUB-21', now()`},
	})
	q := taggedQueryer{database.Pool}
	size := summarySize{shown: 50, counted: mentionsCounted}
	out, in, done, _, err := newestWithin(ctx, q, model.ServerReader, "PUB-21", everyProjectSeen, size, firstReach)
	if err != nil || !done {
		t.Fatalf("the newest links are read within the first reach: %t (%v)", done, err)
	}
	wantOut, wantIn, err := splitClosure(ctx, q, model.ServerReader, "PUB-21", everyProjectSeen, timedClosureLinks)
	if err != nil {
		t.Fatalf("read every link: %v", err)
	}
	if first := wantOut.mentions[0]; first.node.id != accessPrivateDocument || !first.alsoReferences || len(wantIn.mentions) != 0 {
		t.Fatalf("the whole read lists %+v first and %d nodes in, want the block's document, linked both ways, and none", first, len(wantIn.mentions))
	}
	if !reflect.DeepEqual(out.page(0, size.shown), wantOut.page(0, size.shown)) || len(in.mentions) != 0 {
		t.Errorf("the newest links out are\n%+v\nand in\n%+v\nwant\n%+v\nand none", out.page(0, 3), in.mentions, wantOut.page(0, 3))
	}
}

// TestACountOfMentionsDoesNotTellOfHiddenOnes holds the count of each direction to the nodes that
// the reader may see, exact up to 100 and always 101 and more past it, whatever number of newer
// links hide from the reader. A reader who sees none of the nodes that the first reach finds gets the
// whole read next, with no wider reach before it.
func TestACountOfMentionsDoesNotTellOfHiddenOnes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	const alice = `'` + decodableAuthor + `'`
	type counts struct{ seen, hidden int }
	cases := []struct {
		number  int
		out, in counts
	}{
		{11, counts{12, 0}, counts{60, 0}},
		{12, counts{12, 150}, counts{60, 150}},
		{13, counts{60, 0}, counts{130, 0}},
		{14, counts{60, 150}, counts{130, 150}},
		{15, counts{130, 0}, counts{100, 0}},
		{16, counts{130, 150}, counts{100, 150}},
		{17, counts{12, 0}, counts{5000, 0}},
	}
	for _, issue := range cases {
		steps := []struct {
			what, statement string
			args            []any
		}{
			{"write the issue", `insert into issues (key, project_key, number, title, created_by, rank) values ('PUB-' || $1::int, 'PUB', $1::int, 'counted', ` + alice + `, 'U')`, []any{issue.number}},
			{"write its comment", `insert into comments (id, issue_key, author, body) values (('a0000000-0000-4000-8000-' || lpad($1::int::text, 12, '0'))::uuid, 'PUB-' || $1::int, ` + alice + `, 'own')`, []any{issue.number}},
		}
		for _, side := range []struct {
			name, from string
			counts
		}{
			{"out", `('a0000000-0000-4000-8000-' || lpad($1::int::text, 12, '0'))::uuid, '', 'mentions', 'comment', c.id::text`, issue.out},
			{"in", `c.id, '', 'mentions', 'issue', 'PUB-' || $1::int`, issue.in},
		} {
			steps = append(steps, struct {
				what, statement string
				args            []any
			}{"link it " + side.name, `with c as (
					insert into comments (issue_key, author, body)
					select case when n <= $2 then 'PUB-2' else 'PRIV-2' end, ` + alice + `, 'elsewhere' from generate_series(1, $2::int + $3::int) n
					returning id, issue_key
				)
				insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
				select 'comment', ` + side.from + `, now() - case c.issue_key when 'PUB-2' then interval '1 day' else interval '0' end from c`,
				[]any{issue.number, side.seen, side.hidden}})
		}
		for _, step := range steps {
			if _, err := database.Pool.Exec(ctx, step.statement, step.args...); err != nil {
				t.Fatalf("PUB-%d: %s: %v", issue.number, step.what, err)
			}
		}
	}
	for _, issue := range cases {
		key := fmt.Sprintf("PUB-%d", issue.number)
		for _, reader := range []struct {
			name   string
			who    model.Actor
			hidden bool
		}{{"the outsider", accessOutsider, false}, {"the server", model.ServerReader, true}} {
			recorder := &statementRecorder{Queryer: database.Pool}
			out, in, err := ClosureSummary(ctx, recorder, reader.who, key, everyProjectSeen, 50, text.Origins{})
			if err != nil {
				t.Fatalf("summarize %s for %s: %v", key, reader.name, err)
			}
			reaches := 0
			for _, sent := range recorder.statements {
				if sent.sql == ClosureTag+linkEndsQuery() {
					reaches++
				}
			}
			if !reader.hidden && issue.in.hidden > firstReach.nodes && reaches != 1 {
				t.Errorf("%s: the summary of %s looked for its newest links %d times, want once", reader.name, key, reaches)
			}
			for _, side := range []struct {
				name string
				counts
				got DirectionSummary
			}{{"out", issue.out, out}, {"in", issue.in, in}} {
				seen := side.seen
				if reader.hidden {
					seen += side.hidden
				}
				if side.got.MentionCount != min(seen, 101) || side.got.CountIsLeast != (seen > 100) || len(side.got.Mentions) != min(seen, 50) {
					t.Errorf("%s counts %d of %d mentions %s of %s (more: %t) and lists %d; want %d, %t and %d", reader.name, side.got.MentionCount, seen, side.name, key,
						side.got.CountIsLeast, len(side.got.Mentions), min(seen, 101), seen > 100, min(seen, 50))
				}
			}
		}
	}
}

// TestTheLinksSetOnPurposeAreReadWithoutTheMentions reads an issue that 3,000 comments mention and three link to on
// purpose, after a vacuum. The index of every link then answers without its table too, and only the index of
// the links set on purpose holds none of the mentions.
func TestTheLinksSetOnPurposeAreReadWithoutTheMentions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSummaryStates(t, ctx, database.Pool)
	onPurposeKind := slices.DeleteFunc(pmdoc.LinkKinds(), func(kind string) bool { return kind == "mentions" })[0]
	seedInOneTransaction(t, ctx, database.Pool, "many mentions", []struct{ what, statement string }{
		{"the issue", `insert into issues (key, project_key, number, title, created_by, rank) values ('PUB-41', 'PUB', 41, 'mentioned', '` + decodableAuthor + `', 'U')`},
		{"the comments", `insert into comments (id, issue_key, author, body)
			select ('b4000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, 'PUB-2', '` + decodableAuthor + `', 'text' from generate_series(1, 3000) n`},
		{"the links", `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
			select 'comment', c.id, '', 'mentions', 'issue', 'PUB-41', now() from comments c where c.id >= 'b4000000-0000-4000-8000-000000000001' and c.id < 'b5000000-0000-4000-8000-000000000000'
			union all
			select 'comment', c.id, 'b1', '` + onPurposeKind + `', 'issue', 'PUB-41', now() from comments c where c.id >= 'b4000000-0000-4000-8000-000000000001' and c.id < 'b4000000-0000-4000-8000-000000000004'`},
	})
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum (analyze) text_links"); err != nil {
		t.Fatal(err)
	}
	args := closureArgs("PUB-41", model.ServerReader)
	for name, sql := range map[string]string{"in": deliberateLinksInQuery(), "out": deliberateLinksOutQuery()} {
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, ctx, database.Pool, explaintest.Statement{SQL: sql, Args: args}, mode, "json")
			read := 0.0
			for _, node := range explaintest.Nodes(t, plan) {
				if node.Relation == "text_links" {
					read += node.Loops * (node.Rows + node.RowsRemovedByFilter)
				}
			}
			if read > 100 || name == "in" && read < 3 {
				t.Errorf("under %s the links %s set on purpose take %.0f rows of text_links, want the 3 links and few others:\n%s", mode, name, read, explaintest.Outline(t, plan))
			}
		}
	}
}

// TestTheNewestLinksAreDoneOnlyWhereNoLinkLeftOutStandsBeforeThem reads, for each way in which a read can leave a
// link out, an issue whose first rows or whose count would then be wrong: newestWithin says there that it is not
// done. The last issue is linked by the retired document of an issue that it mentions, which is the same node.
func TestTheNewestLinksAreDoneOnlyWhereNoLinkLeftOutStandsBeforeThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSummaryStates(t, ctx, database.Pool)
	type link struct{ comment, hoursAgo int }
	type text struct {
		writtenHoursAgo, editedHoursAgo int
		mentions                        []link
	}
	const mentionedIssue = 1
	cases := []struct {
		name  string
		own   []text
		into  []link
		size  summarySize
		reach newestReach
		done  bool
	}{
		{"a newer link into it from a node that it mentions",
			[]text{{6, 0, []link{{11, 7}, {12, 8}, {13, 9}, {14, 10}}}, {20, 0, []link{{21, 20}, {22, 20}}}},
			[]link{{31, 1}, {32, 2}, {33, 3}, {34, 4}, {21, 5}, {22, 6}},
			summarySize{shown: 2, counted: 2}, newestReach{comments: 100, documents: 10, linksIn: 5, nodes: 4}, false},
		{"nodes that link into it",
			[]text{{1, 0, []link{{11, 1}}}}, []link{{31, 1}, {32, 2}, {33, 3}, {34, 4}, {35, 5}},
			summarySize{shown: 2, counted: 4}, newestReach{comments: 100, documents: 10, linksIn: 1000, nodes: 2}, false},
		{"links into it",
			[]text{{1, 0, []link{{11, 1}}}}, []link{{31, 1}, {32, 2}, {33, 3}, {34, 4}, {35, 5}},
			summarySize{shown: 2, counted: 4}, newestReach{comments: 100, documents: 10, linksIn: 3, nodes: 10}, false},
		{"a comment with a newer link than an edited one",
			[]text{{1, 0, []link{{11, 1}}}, {40, 2, []link{{12, 30}, {13, 31}}}, {10, 0, []link{{14, 10}}}}, nil,
			summarySize{shown: 2, counted: 2}, newestReach{comments: 1, documents: 10, linksIn: 1000, nodes: 10}, false},
		{"only older links",
			[]text{{1, 0, []link{{mentionedIssue, 1}, {11, 2}, {12, 3}}}}, []link{{31, 1}, {32, 2}, {33, 3}, {34, 4}},
			summarySize{shown: 2, counted: 1}, newestReach{comments: 100, documents: 10, linksIn: 1000, nodes: 2}, true},
	}
	write := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	const ago = `'2026-06-01T00:00:00Z'::timestamptz - interval '1 hour' * `
	elsewhere := func(number int) string { return fmt.Sprintf("b5000000-0000-4000-8000-%012d", number) }
	write("write the comments elsewhere", `insert into comments (id, issue_key, author, body)
		select ('b5000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, 'PUB-2', '`+decodableAuthor+`', 'elsewhere' from generate_series(1, 40) n`)
	for index, test := range cases {
		number := 61 + index
		issue := fmt.Sprintf("PUB-%d", number)
		write("write the issue", `insert into issues (key, project_key, number, title, created_by, rank) values ($1, 'PUB', $2, 'left out', '`+decodableAuthor+`', $1)`, issue, number)
		for place, own := range test.own {
			id := fmt.Sprintf("b6000000-0000-4000-8000-%06d%06d", number, place)
			write("write a comment of the issue", `insert into comments (id, issue_key, author, body, created_at, edited_at)
				values ($1, $2, '`+decodableAuthor+`', 'own', `+ago+`$3::int, case when $4::int > 0 then `+ago+`$4::int end)`, id, issue, own.writtenHoursAgo, own.editedHoursAgo)
			for _, mention := range own.mentions {
				kind, address := "comment", elsewhere(mention.comment)
				if mention.comment == mentionedIssue {
					kind, address = "issue", "PUB-2"
				}
				write("mention a node", `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
					values ('comment', $1, '', 'mentions', $2, $3, `+ago+`$4::int)`, id, kind, address, mention.hoursAgo)
			}
		}
		for _, into := range test.into {
			write("mention the issue", `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
				values ('comment', $1, '', 'mentions', 'issue', $2, `+ago+`$3::int)`, elsewhere(into.comment), issue, into.hoursAgo)
		}
		if test.done {
			write("mention the issue in a retired document", `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_version, created_at)
				select 'artifact', a.id, 'b1', 'mentions', 'issue', $1, 1, `+ago+`50 from artifacts a where a.ref_key = 'PUB-2/retired'`, issue)
		}
		q := taggedQueryer{database.Pool}
		out, in, done, _, err := newestWithin(ctx, q, model.ServerReader, issue, everyProjectSeen, test.size, test.reach)
		if err != nil {
			t.Fatalf("%s: read the newest links: %v", test.name, err)
		}
		if done != test.done {
			t.Errorf("the read leaves out %s and says that it is done: %t, want %t", test.name, done, test.done)
		}
		if !done {
			continue
		}
		wantOut, wantIn, err := splitClosure(ctx, q, model.ServerReader, issue, everyProjectSeen, timedClosureLinks)
		if err != nil {
			t.Fatalf("%s: read every link: %v", test.name, err)
		}
		if test.done && !wantOut.mentions[0].alsoReferences {
			t.Errorf("the whole read lists %+v first, want the issue of the retired document, linked both ways", wantOut.mentions[0])
		}
		for _, side := range []struct {
			name      string
			got, want summaryList
		}{{"out", out, wantOut}, {"in", in, wantIn}} {
			if got, want := side.got.page(0, test.size.shown), side.want.page(0, test.size.shown); !reflect.DeepEqual(got, want) {
				t.Errorf("the read leaves out %s: the newest mentions %s are\n%+v\nwant\n%+v", test.name, side.name, got, want)
			}
		}
	}
}
