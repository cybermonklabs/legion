//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	m2ChildEnv      = "M2_CHILD_DSN"
	m2RenderingLive = "The first paragraph %d.\n\n- alpha\n- beta\n"
	m2RenderingFrom = "- alpha\n- beta"
	m2RenderingTo   = "* alpha\n* beta"
)

func init() {
	dsn := os.Getenv(m2ChildEnv)
	if dsn == "" {
		return
	}
	ctx := context.Background()
	database, err := store.Open(ctx, dsn)
	if err != nil {
		fmt.Println("M2 child cannot open:", err)
		os.Exit(3)
	}
	service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, BuildCommit: "m2-loop"})
	pass := service.blockIndexPass()
	for n := 0; ; n++ {
		begun := time.Now()
		wait := pass(ctx)
		fmt.Printf("M2TICK %d took_ms=%d wait_ms=%d\n", n, time.Since(begun).Milliseconds(), wait.Milliseconds())
		time.Sleep(wait)
	}
}

func m2Number(name string, otherwise int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return otherwise
}

func m2Blocks(q float64) int {
	points := [][2]float64{{0, 1}, {0.1, 4}, {0.25, 10}, {0.5, 23}, {0.75, 55}, {0.9, 127}, {0.99, 746}, {1, 5175}}
	for i := 1; i < len(points); i++ {
		if a, b := points[i-1], points[i]; q <= b[0] {
			at := (q - a[0]) / (b[0] - a[0])
			return max(1, int(math.Round(math.Exp(math.Log(a[1])+at*(math.Log(b[1])-math.Log(a[1]))))))
		}
	}
	return 5175
}

var m2Words = []string{"window", "server", "the", "writer", "holds", "of", "a", "lock", "until", "commit", "and", "row", "index", "vector", "issue", "repair"}

func m2Text(random *rand.Rand, characters int) string {
	var text strings.Builder
	for text.Len() < characters {
		fmt.Fprintf(&text, "%s%d ", m2Words[random.Intn(len(m2Words))], random.Intn(997))
	}
	return text.String() + "end."
}

func m2Document(random *rand.Rand, number, blocks int) string {
	sections := max(1, int(math.Round(float64(blocks)/2.33)))
	characters := min(830, 980_000/sections-60)
	var body strings.Builder
	left := blocks
	for s := 0; s < sections && left > 0; s++ {
		if blocks > 1 {
			fmt.Fprintf(&body, "## Section %d of document %d\n\n", s, number)
			left--
		}
		if s%3 == 2 && left > 1 {
			fmt.Fprintf(&body, "%s\n\n%s\n\n", m2Text(random, characters/2), m2Text(random, characters/2))
			left -= 2
		} else {
			fmt.Fprintf(&body, "%s\n\n", m2Text(random, characters))
			left--
		}
	}
	return body.String()
}

func m2Spread(times []time.Duration) string {
	if len(times) == 0 {
		return "none"
	}
	sorted := slices.Clone(times)
	slices.Sort(sorted)
	var sum time.Duration
	for _, d := range sorted {
		sum += d
	}
	at := func(q float64) time.Duration {
		return sorted[min(len(sorted)-1, int(q*float64(len(sorted))))].Round(100 * time.Microsecond)
	}
	return fmt.Sprintf("n=%d mean=%s p50=%s p90=%s p95=%s p99=%s max=%s", len(sorted), (sum / time.Duration(len(sorted))).Round(100*time.Microsecond),
		at(0.5), at(0.9), at(0.95), at(0.99), sorted[len(sorted)-1].Round(100*time.Microsecond))
}

type m2Child struct {
	command *exec.Cmd
	output  *bytes.Buffer
}

func m2Start(t *testing.T, dsn string) *m2Child {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := &m2Child{command: exec.Command(self), output: new(bytes.Buffer)}
	child.command.Env = append(os.Environ(), m2ChildEnv+"="+dsn)
	child.command.Stdout, child.command.Stderr = child.output, child.output
	if err := child.command.Start(); err != nil {
		t.Fatal(err)
	}
	return child
}

var m2Tick = regexp.MustCompile(`M2TICK \d+ took_ms=(\d+) wait_ms=(\d+)`)

func (c *m2Child) kill(t *testing.T, label string) {
	t.Helper()
	_ = c.command.Process.Kill()
	_ = c.command.Wait()
	var took []time.Duration
	quick := 0
	for _, tick := range m2Tick.FindAllStringSubmatch(c.output.String(), -1) {
		ms, _ := strconv.Atoi(tick[1])
		took = append(took, time.Duration(ms)*time.Millisecond)
		if tick[2] == "2000" {
			quick++
		}
	}
	t.Logf("M2 %s: the server's ticks %s; %d asked for the short wait", label, m2Spread(took), quick)
	lines, seen := strings.Split(c.output.String(), "\n"), map[string]int{}
	for _, line := range lines {
		if strings.Contains(line, "M2TICK") || strings.Contains(line, " INFO ") || strings.TrimSpace(line) == "" {
			continue
		}
		line = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f-]{27}|time=\S+ |^\S+ \S+ `).ReplaceAllString(line, "")
		seen[line[:min(len(line), 220)]]++
	}
	for line, n := range seen {
		t.Logf("M2 %s: %d times: %s", label, n, line)
	}
}

func TestMeasurement2TheWholeRepair(t *testing.T) {
	database, service := activeMembershipService(t)
	ctx := t.Context()
	random := rand.New(rand.NewSource(7301))
	exec := func(sql string, args ...any) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `set local statement_timeout = 0`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%.80s: %v", sql, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	count := func(sql string, args ...any) (n int) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatalf("%.80s: %v", sql, err)
		}
		return n
	}
	var settings string
	if err := database.Pool.QueryRow(ctx, `select string_agg(name || '=' || setting || coalesce(unit, ''), ' ' order by name) from pg_settings
		where name in ('fsync', 'synchronous_commit', 'full_page_writes', 'shared_buffers')`).Scan(&settings); err != nil {
		t.Fatal(err)
	}
	t.Logf("M2 server: %s", settings)

	const issues = 50
	exec(`insert into issues (key, project_key, number, title, created_by, rank)
		select 'CORE-' || n, 'CORE', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'W' || lpad(n::text, 4, '0') from generate_series(3, $1::int) n`, issues)
	begun := time.Now()
	documents, texts, edited := m2Number("M2_DOCUMENTS", 300), map[string]string{}, []string{}
	issueOf := map[string]string{}
	for d := range documents {
		blocks := m2Blocks((float64(d) + 0.5) / float64(documents))
		body, issue := m2Document(random, d, blocks), fmt.Sprintf("CORE-%d", 1+d%issues)
		id := createOwedDocument(t, database, service, issue, "", fmt.Sprintf("measured-%d", d), body, "")
		settle(t, database, id)
		if err := service.Evict(ctx, id); err != nil {
			t.Fatal(err)
		}
		texts[id], issueOf[id] = body, issue
		if at := d * 100 / documents; at >= 40 && at < 50 {
			edited = append(edited, id)
		}
	}
	causes := map[string][]string{}
	const spelled, hashed = "the stored text has another spelling", "a block row has another hash"
	formerly := map[string][]string{}
	for k, reason := range []string{string(refusedLiveText), string(refusedLoad), string(refusedParse), string(refusedRetiredIndex), string(refusedIndex), string(refusedUnnamed), spelled, hashed} {
		for n := range 3 {
			body := fmt.Sprintf("The first paragraph %d.\n\nThe second paragraph.\n", n)
			if reason == spelled {
				body = fmt.Sprintf(m2RenderingLive, n)
			}
			id := createOwedDocument(t, database, service, fmt.Sprintf("CORE-%d", 1+n), "", fmt.Sprintf("cause-%d-%d", k, n), body, "")
			settle(t, database, id)
			if reason == spelled || reason == hashed {
				formerly[reason] = append(formerly[reason], id)
			} else {
				causes[reason] = append(causes[reason], id)
			}
		}
	}
	comments, messages, asks := m2Number("M2_COMMENTS", 3000), m2Number("M2_MESSAGES", 600), m2Number("M2_ASKS", 240)
	body := `(select string_agg('Paragraph ' || p || ' of item ' || n || ' says ' || repeat('window writer holds the lock until commit ', 4 + (n * p) % 9), E'\n\n')
		from generate_series(1, case when n % 100 < 90 then 1 + n % 3 when n % 100 < 98 then 8 else 40 end) p)`
	exec(`insert into comments (issue_key, author, body) select 'CORE-' || (1 + n % $2::int), '{"kind":"user","id":"alice"}', `+body+` from generate_series(1, $1::int) n`, comments, issues)
	exec(`insert into messages (issue_key, author, body) select 'CORE-' || (1 + n % $2::int), '{"kind":"user","id":"alice"}', `+body+` from generate_series(1, $1::int) n`, messages, issues)
	exec(`insert into asks (issue_key, author, question, options) select 'CORE-' || (1 + n % $2::int), '{"kind":"session","id":"asker"}', `+body+`, '[{"label":"eu"}]' from generate_series(1, $1::int) n`, asks, issues)
	bare := m2Number("M2_BARE", 100_000)
	exec(`insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		select 'CORE-2', 'CORE', 'bare-' || n, 'bare-' || n || '.png', 'image', false, '{"kind":"user","id":"alice"}' from generate_series(1, $1::int) n`, bare)
	cursors, idle := BlockIndexCursors{}, 0
	for ticks := 0; idle < 3; ticks++ {
		tick, err := service.ReconcileBlockIndex(ctx, cursors, liveAheadDocuments{})
		if err != nil {
			t.Fatal(err)
		}
		cursors = tick.Cursor
		if tick.Documents+tick.ItemBlocks+tick.Windows+tick.Items+tick.Texts == 0 {
			idle++
		} else {
			idle = 0
		}
		if ticks > 2000 {
			t.Fatal("the fixture's index does not come to rest")
		}
	}
	const windowKinds = `('document_block', 'comment_block', 'message_block', 'ask_part')`
	exec(`update embeddings e set model = 'm', embedded_hash = content_hash, embedded_at = now(),
		embedding = (select array_agg(random()::real) from generate_series(1, 1536) where e.id is not null)::vector where kind in ` + windowKinds)
	exec(`delete from embedding_queue where kind in ` + windowKinds)
	for reason, ids := range causes {
		for _, id := range ids {
			switch lastingRefusal(reason) {
			case refusedLiveText:
				exec(`update artifact_versions set markdown = 'A different stored paragraph.' where artifact_id = $1 and number = 1`, id)
				exec(`update document_block_versions set version = null where artifact_id = $1`, id)
			case refusedLoad:
				membershipUnreadableSource(t, database, service, id, "unloadable")
			case refusedParse:
				exec(`update artifact_versions set markdown = E':::callout{#b7 kind="note" title="T"}\n## Inside\n' where artifact_id = $1 and number = 1`, id)
			case refusedRetiredIndex:
				retireCommitted(t, database, id)
				exec(`delete from document_block_versions where artifact_id = $1`, id)
			case refusedUnnamed:
				exec(`insert into artifact_versions (artifact_id, number, markdown, authors) select artifact_id, 2, markdown || E'\n\nA paragraph that only the newer version holds.\n', authors from artifact_versions where artifact_id = $1 and number = 1`, id)
				retireCommitted(t, database, id)
			case refusedIndex:
				exec(`update artifact_versions set markdown = 'A different stored paragraph.' where artifact_id = $1 and number = 1`, id)
				membershipUnreadableSource(t, database, service, id, "no state")
			}
		}
	}
	for _, id := range formerly[spelled] {
		exec(`update artifact_versions set markdown = replace(markdown, $2, $3), renderer_version = $4 where artifact_id = $1 and number = 1`, id, m2RenderingFrom, m2RenderingTo, pmdoc.RendererVersion)
	}
	for _, id := range formerly[hashed] {
		exec(`update document_blocks set text_sha256 = repeat('0', 64) where artifact_id = $1 and block_id = (select min(block_id) from document_blocks where artifact_id = $1)`, id)
	}
	retired := 0
	for id := range texts {
		if retired == 5 || slices.Contains(edited, id) {
			continue
		}
		retireCommitted(t, database, id)
		if retired < 2 {
			exec(`update document_block_versions set version = null where artifact_id = $1`, id)
		}
		retired++
	}
	exec(`create table m2_right as select e.kind, e.id, split_part(replace(replace(replace(e.id, 'comment/', ''), 'message/', ''), 'ask/', ''), '#', 1) as owner, e.covers,
		md5(e.embedding::text || e.text_snapshot || e.content_hash || e.embedded_hash || e.embedded_at::text || e.model) as rest,
		('x' || substr(md5(e.id), 1, 4))::bit(16)::int % 3 = 0 as kept from embeddings e where e.kind in ` + windowKinds)
	exec(`create unique index on m2_right (kind, id)`)
	exec(`create table m2_apart (owner text primary key)`)
	for _, id := range edited {
		exec(`insert into m2_apart values ($1)`, id)
	}
	for _, ids := range causes {
		for _, id := range ids {
			exec(`insert into m2_apart values ($1)`, id)
		}
	}
	t.Logf("M2 fixture in %s: %d documents, %d blocks, %d windows (largest %d); %d comments with %d windows, %d messages with %d, %d asks with %d; %d artifacts with no version", time.Since(begun).Round(time.Second),
		documents+24, count(`select count(*) from document_blocks`), count(`select count(*) from embeddings where kind = 'document_block'`),
		count(`select max(n) from (select count(*) n from embeddings where kind = 'document_block' group by split_part(id, '#', 1)) w`),
		comments, count(`select count(*) from embeddings where kind = 'comment_block'`), messages, count(`select count(*) from embeddings where kind = 'message_block'`),
		asks, count(`select count(*) from embeddings where kind = 'ask_part'`), bare)

	reset := func(complete bool) {
		t.Helper()
		exec(`delete from embedding_window_membership_owed`)
		if complete {
			exec(`update embedding_window_membership_repair set writers_drained_at = now(), seed_kind = 4, after_id = null, completed_at = now() where id`)
			return
		}
		exec(`update embedding_window_membership_repair set writers_drained_at = default, seed_kind = default, after_id = default, completed_at = default where id`)
		exec(`update embeddings e set covers = array['obsolete'] from m2_right r where r.kind = e.kind and r.id = e.id and not r.kept`)
		exec(`drop table if exists m2_place`)
		exec(`create table m2_place as select e.kind, e.id, e.ctid::text || e.xmin::text as place from embeddings e join m2_right r using (kind, id) where r.kept and e.covers = r.covers and r.owner not in (select owner from m2_apart)`)
	}
	var listedIDs []string
	for _, ids := range causes {
		listedIDs = append(listedIDs, ids...)
	}
	verify := func(label string) {
		t.Helper()
		if gone := count(`select count(*) from m2_right r left join embeddings e using (kind, id) where r.owner = any($1) and (e.id is null or e.text_snapshot = '')`, listedIDs); gone != 0 {
			t.Errorf("M2 %s: %d windows of the documents that stay listed are gone", label, gone)
		} else {
			t.Logf("M2 %s: every window of the documents that stay listed is there", label)
		}
		listed := map[string]int{}
		wrong := 0
		for id, reason := range membershipReasons(t, database) {
			listed[reason]++
			if reason == "" || !slices.Contains(causes[reason], id) {
				wrong++
				t.Logf("M2 %s: listed out of place: %s %q", label, id, reason)
			}
		}
		t.Logf("M2 %s: left by reason %v", label, listed)
		for reason := range causes {
			if listed[reason] != 3 {
				t.Errorf("M2 %s: %d documents listed with %q, want 3", label, listed[reason], reason)
			}
		}
		complete := count(`select count(*) from embedding_window_membership_repair where completed_at is not null`)
		stale := count(`select count(*) from m2_right r left join embeddings e using (kind, id) where r.owner not in (select owner from m2_apart) and e.covers is distinct from r.covers`)
		changed := count(`select count(*) from m2_right r left join embeddings e using (kind, id) where r.owner not in (select owner from m2_apart)
			and md5(e.embedding::text || e.text_snapshot || e.content_hash || e.embedded_hash || e.embedded_at::text || e.model) is distinct from r.rest`)
		moved := count(`select count(*) from m2_place p left join embeddings e using (kind, id) where p.place is distinct from e.ctid::text || e.xmin::text`)
		queued := count(`select count(*) from embedding_queue q join m2_right r using (kind, id) where r.owner not in (select owner from m2_apart)`)
		obsolete := count(`select count(*) from embeddings e where covers = array['obsolete'] and split_part(e.id, '#', 1) = any($1)`, edited)
		t.Logf("M2 %s: complete %d; of the windows of documents nobody edits %d have wrong block IDs, %d changed beside them, %d of %d right rows were written again, %d wait for a model call; the edited documents have %d windows with the old IDs",
			label, complete, stale, changed, moved, count(`select count(*) from m2_place`), queued, obsolete)
		if complete != 1 || wrong != 0 || stale != 0 || changed != 0 || moved != 0 || queued != 0 || obsolete != 0 {
			t.Errorf("M2 %s: the repair did not end right", label)
		}
	}

	reset(false)
	drainMembershipWriters(t, database)
	seeding := time.Now()
	for size, batches := 1, 0; ; batches++ {
		batch, err := refs.SeedWindowMembershipBatch(ctx, database.Pool, size)
		if err != nil {
			t.Fatal(err)
		}
		if batch.Seeded {
			t.Logf("M2 seed: %d batches in %s", batches+1, time.Since(seeding).Round(time.Millisecond))
			break
		}
		size = store.NextTimedBatch(size, windowMembershipSeedBatchMost, batch.Held, store.BM25CountsFillBatchTarget, batch.NewKind)
	}
	for _, kind := range refs.WindowMembershipRepairKinds {
		ids, err := refs.WindowMembershipOwners(ctx, database.Pool, kind, "", 1_000_000)
		if err != nil {
			t.Fatal(err)
		}
		var whole, waits, refused []time.Duration
		type large struct {
			windows int
			took    time.Duration
			waited  time.Duration
		}
		var larges []large
		for n, id := range ids {
			issue := issueOf[id]
			stop, longest := make(chan struct{}), make(chan time.Duration, 1)
			polled := kind == "document" && issue != "" && n%2 == 0
			if polled {
				go func() {
					var most time.Duration
					for {
						select {
						case <-stop:
							longest <- most
							return
						default:
						}
						asked := time.Now()
						if tx, err := database.Pool.Begin(context.Background()); err == nil {
							if err := store.LockOwner(context.Background(), tx, store.IssueOwner(issue)); err == nil {
								most = max(most, time.Since(asked))
							}
							_ = tx.Rollback(context.Background())
						}
						time.Sleep(2 * time.Millisecond)
					}
				}()
			}
			asked := time.Now()
			settled, err := service.repairWindowOwner(ctx, kind, id)
			took := time.Since(asked)
			close(stop)
			var refusal lastingRefusal
			switch {
			case errors.As(err, &refusal):
				refused = append(refused, took)
				continue
			case err != nil || !settled:
				t.Logf("M2 owner %s %s: settled %t, %v", kind, id, settled, err)
				if polled {
					<-longest
				}
				continue
			}
			whole = append(whole, took)
			var waited time.Duration
			if polled {
				waited = <-longest
				waits = append(waits, waited)
			}
			if kind == "document" {
				larges = append(larges, large{count(`select count(*) from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1`, id), took, waited})
			}
		}
		t.Logf("M2 owner time, %s: %s", kind, m2Spread(whole))
		if kind == "document" {
			t.Logf("M2 owner time, document refused: %s", m2Spread(refused))
			t.Logf("M2 another writer of the same issue waited: %s", m2Spread(waits))
			slices.SortFunc(larges, func(a, b large) int { return b.windows - a.windows })
			for _, l := range larges[:min(6, len(larges))] {
				t.Logf("M2 large document, %d windows: whole %s, waited %s", l.windows, l.took.Round(time.Millisecond), l.waited.Round(time.Millisecond))
			}
		}
	}

	people := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: 2 * time.Second, BuildCommit: "m2-people"})
	defer func() { _ = people.Shutdown(context.Background()) }()
	alice := model.Actor{Kind: "user", ID: "alice"}
	edit := func(turn int) (time.Duration, error) {
		id := edited[turn%len(edited)]
		precondition, err := replacementPrecondition(ctx, people, id)
		if err != nil {
			return 0, err
		}
		asked := time.Now()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return 0, err
		}
		defer tx.Rollback(context.Background())
		joined, ledger := people.Join(ctx, tx)
		defer ledger.Discard()
		if _, err := people.ReplaceText(joined, id, texts[id]+fmt.Sprintf("\nEdit %d by a person.\n", turn), alice, precondition); err != nil {
			return 0, err
		}
		err = ledger.Commit(ctx)
		return time.Since(asked), err
	}
	comment := func(turn int) (time.Duration, error) {
		asked := time.Now()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return 0, err
		}
		defer tx.Rollback(context.Background())
		issue := fmt.Sprintf("CORE-%d", 1+turn%issues)
		if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', $2)`, issue, fmt.Sprintf("A person's comment %d.", turn)); err != nil {
			return 0, err
		}
		err = tx.Commit(ctx)
		return time.Since(asked), err
	}
	turns := 0
	beside := func(label string, during func()) {
		t.Helper()
		stop := make(chan struct{})
		var group sync.WaitGroup
		results := make([][]time.Duration, 2)
		failures := make([]map[string]int, 2)
		first := turns
		turns += 100_000
		for i, work := range []struct {
			pause time.Duration
			do    func(int) (time.Duration, error)
		}{{150 * time.Millisecond, edit}, {100 * time.Millisecond, comment}} {
			failures[i] = map[string]int{}
			group.Go(func() {
				for turn := first; ; turn++ {
					select {
					case <-stop:
						return
					case <-time.After(work.pause):
					}
					took, err := work.do(turn)
					if err != nil {
						failures[i][err.Error()[:min(160, len(err.Error()))]]++
						continue
					}
					results[i] = append(results[i], took)
				}
			})
		}
		started := time.Now()
		during()
		close(stop)
		group.Wait()
		t.Logf("M2 %s took %s", label, time.Since(started).Round(100*time.Millisecond))
		t.Logf("M2 %s, a person's document edit: %s; failed %v", label, m2Spread(results[0]), failures[0])
		t.Logf("M2 %s, a person's comment: %s; failed %v", label, m2Spread(results[1]), failures[1])
	}
	dsn := database.Pool.Config().ConnString()
	pause := time.Duration(m2Number("M2_SECONDS", 60)) * time.Second
	state := func() (seedKind int, after bool, open, listed int, complete bool) {
		if err := database.Pool.QueryRow(ctx, `select seed_kind, after_id is not null, (select count(*) from embedding_window_membership_owed where reason is null),
			(select count(*) from embedding_window_membership_owed where reason is not null), completed_at is not null from embedding_window_membership_repair where id`).
			Scan(&seedKind, &after, &open, &listed, &complete); err != nil {
			t.Fatal(err)
		}
		return
	}
	alone := func(label string) {
		reset(true)
		child := m2Start(t, dsn)
		beside(label, func() { time.Sleep(pause) })
		child.kill(t, label)
	}
	repaired := func(label string, kills bool) {
		reset(false)
		child := m2Start(t, dsn)
		killed, most, before := 0, 0, 0
		beside(label, func() {
			started := time.Now()
			for {
				seedKind, after, open, listed, complete := state()
				most = max(most, open)
				if complete {
					t.Logf("M2 %s: complete after %s, %d owners were open at most, %d listed", label, time.Since(started).Round(100*time.Millisecond), most, listed)
					return
				}
				if kills && (killed == 0 && seedKind == 0 && after || killed == 1 && seedKind == 4 && open < most/2 && open != before) {
					child.kill(t, fmt.Sprintf("%s, kill %d", label, killed+1))
					killed++
					seedKind, after, left, _, _ := state()
					t.Logf("M2 %s: SIGKILL %d at %s with the seed at kind %d (inside it: %t) and %d owners open", label, killed, time.Since(started).Round(100*time.Millisecond), seedKind, after, left)
					child = m2Start(t, dsn)
				}
				before = open
				if time.Since(started) > 25*time.Minute {
					t.Errorf("M2 %s: not complete after 25 minutes, %d owners open, seed at kind %d", label, open, seedKind)
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
		child.kill(t, label)
		if kills && killed != 2 {
			t.Errorf("M2 %s: %d kills, want 2: this run proves no restart", label, killed)
		}
		verify(label)
	}
	alone("without the repair, 1")
	repaired("beside the repair, 1", false)
	alone("without the repair, 2")
	repaired("beside the repair with two kills, 2", true)
}
