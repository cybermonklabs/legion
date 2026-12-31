//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type raceWindow struct{ covers, text, hash string }

func raceWindows(t *testing.T, database *store.Store, id string) map[string]raceWindow {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select split_part(id, '#', 2), array_to_string(covers, ' '), text_snapshot, content_hash
		from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1`, id)
	if err != nil {
		t.Fatal(err)
	}
	windows := map[string]raceWindow{}
	var suffix string
	var w raceWindow
	if _, err := pgx.ForEachRow(rows, []any{&suffix, &w.covers, &w.text, &w.hash}, func() error {
		windows[suffix] = w
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return windows
}

func TestZZTheRepairBesideEditsLosesNoWindow(t *testing.T) {
	ctx := t.Context()
	database, service := activeMembershipService(t)
	random := rand.New(rand.NewSource(7301))
	const issues, editors = 12, 3
	documents, seconds, repairers := m2Number("RACE_DOCUMENTS", 36), m2Number("RACE_SECONDS", 90), m2Number("RACE_REPAIRERS", 4)
	membershipExec(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		select 'CORE-' || n, 'CORE', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'W' || lpad(n::text, 4, '0') from generate_series(3, $1::int) n`, issues)
	var ids []string
	texts := map[string]string{}
	for d := range documents {
		body := m2Document(random, d, 6+d%30)
		id := createOwedDocument(t, database, service, fmt.Sprintf("CORE-%d", 1+d%issues), "", fmt.Sprintf("raced-%d", d), body, "")
		settle(t, database, id)
		if err := service.Evict(ctx, id); err != nil {
			t.Fatal(err)
		}
		ids, texts[id] = append(ids, id), body
	}
	rest := func(server *Service, when string) {
		t.Helper()
		cursors, idle := BlockIndexCursors{}, 0
		for ticks := 0; idle < 3; ticks++ {
			tick, err := server.ReconcileBlockIndex(ctx, cursors, liveAheadDocuments{})
			if err != nil {
				t.Fatal(err)
			}
			cursors = tick.Cursor
			if tick.Documents+tick.ItemBlocks+tick.Windows+tick.Items+tick.Texts == 0 {
				idle++
			} else {
				idle = 0
			}
			if ticks > 1000 {
				t.Fatalf("RACE the index does not come to rest %s", when)
			}
		}
	}
	rest(service, "before the race")

	judge := func(server *Service, when string) (wrong int) {
		t.Helper()
		windows, lostRuns, stale := 0, 0, 0
		for _, id := range ids {
			var stored string
			var number int
			if err := database.Pool.QueryRow(ctx, `select markdown, number from artifact_versions where artifact_id = $1 order by number desc limit 1`, id).Scan(&stored, &number); err != nil {
				t.Fatal(err)
			}
			got := raceWindows(t, database, id)
			membershipExec(t, database, `delete from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1`, id)
			membershipExec(t, database, `delete from embedding_queue where kind = 'document_block' and split_part(id, '#', 1) = $1`, id)
			if windowed, err := server.windowDocument(ctx, id); err != nil || !windowed {
				t.Fatalf("RACE the fresh windows of %s: %t, %v", id, windowed, err)
			}
			want := raceWindows(t, database, id)
			var differs []string
			for suffix, w := range want {
				switch g, held := got[suffix]; {
				case !held:
					differs = append(differs, "lost "+suffix)
				case g.text != w.text || g.hash != w.hash:
					differs = append(differs, "old text "+suffix)
				case g.covers != w.covers:
					differs = append(differs, "wrong blocks "+suffix)
				}
			}
			for suffix := range got {
				if _, held := want[suffix]; !held {
					differs = append(differs, "left over "+suffix)
				}
				if got[suffix].covers == "obsolete" {
					stale++
				}
			}
			lost, _ := twentyLostText(stored, twentyWindows(t, database, id))
			lostRuns += len(lost)
			windows += len(want)
			if len(differs) > 0 {
				wrong++
				slices.Sort(differs)
				if wrong <= 4 {
					t.Logf("RACE %s: document %s at version %d differs in %d of %d windows: %.200s", when, id, number, len(differs), len(want), strings.Join(differs, ", "))
				}
			}
		}
		t.Logf("RACE %s: %d of %d documents differ from their fresh windows; %d windows, %d spoiled ones left, %d word runs of the stored texts in no fresh window", when, wrong, len(ids), windows, stale, lostRuns)
		return wrong
	}

	spoil := func(id string) error {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(context.Background())
		if _, _, err := lockArtifactOwner(ctx, tx, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update embeddings set covers = array['obsolete'] where kind = 'document_block' and split_part(id, '#', 1) = $1 and random() < 0.6`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into embedding_window_membership_owed (kind, id) values ('document', $1) on conflict (kind, id) do update set reason = null`, id); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	for _, id := range ids {
		if err := spoil(id); err != nil {
			t.Fatal(err)
		}
	}
	if wrong := judge(service, "control: spoiled, not repaired"); wrong < len(ids)*3/4 {
		t.Fatalf("RACE the comparison sees %d of %d spoiled documents", wrong, len(ids))
	}

	people := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Second, BuildCommit: "race-people"})
	server := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, BuildCommit: "race-server"})
	defer func() { _ = server.Shutdown(context.Background()) }()
	drainMembershipWriters(t, database)
	type span struct{ from, to time.Time }
	var mu sync.Mutex
	edits, repairs := map[string][]span{}, map[string][]span{}
	answers := map[string]int{}
	note := func(what string) { mu.Lock(); answers[what]++; mu.Unlock() }
	alice := model.Actor{Kind: "user", ID: "alice"}
	editing, stopEdits := context.WithCancel(ctx)
	defer stopEdits()
	repairing, stopRepairs := context.WithCancel(ctx)
	defer stopRepairs()
	serving, stopServing := context.WithCancel(ctx)
	defer stopServing()
	var group, ordinary sync.WaitGroup
	for editor := range editors {
		group.Go(func() {
			own := rand.New(rand.NewSource(int64(editor)))
			for turn := 0; editing.Err() == nil; turn++ {
				time.Sleep(time.Duration(100+own.Intn(300)) * time.Millisecond)
				id := ids[(turn*editors+editor)%len(ids)]
				parts := strings.Split(strings.TrimSpace(texts[id]), "\n\n")
				at := 1 + own.Intn(len(parts)-1)
				switch turn / len(ids) * editors % 5 {
				case 0:
					parts = append(parts, fmt.Sprintf("Edit %d by a person.", turn))
				case 1:
					parts = slices.Delete(parts, at, at+1)
				case 2:
					parts[at] = fmt.Sprintf("Turn %d writes this paragraph whole.", turn)
				case 3:
					parts = append([]string{fmt.Sprintf("A new first paragraph %d.", turn)}, parts...)
				}
				precondition, err := replacementPrecondition(ctx, people, id)
				if err != nil {
					note("edit: " + err.Error()[:min(90, len(err.Error()))])
					continue
				}
				from := time.Now()
				err = func() error {
					tx, err := database.Pool.Begin(ctx)
					if err != nil {
						return err
					}
					defer tx.Rollback(context.Background())
					joined, ledger := people.Join(ctx, tx)
					defer ledger.Discard()
					if _, err := people.ReplaceText(joined, id, strings.Join(parts, "\n\n")+"\n", alice, precondition); err != nil {
						return err
					}
					return ledger.Commit(ctx)
				}()
				if err != nil {
					note("edit: " + err.Error()[:min(90, len(err.Error()))])
					continue
				}
				mu.Lock()
				answers["edit saved"]++
				edits[id] = append(edits[id], span{from, time.Now()})
				mu.Unlock()
			}
		})
	}
	ordinary.Go(func() {
		cursors := BlockIndexCursors{}
		for serving.Err() == nil {
			tick, err := server.ReconcileBlockIndex(ctx, cursors, liveAheadDocuments{})
			if err != nil {
				note("ordinary pass: " + err.Error()[:min(90, len(err.Error()))])
			}
			cursors = tick.Cursor
			if tick.Windows > 0 {
				note("ordinary pass with windows")
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
	repairer := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, BuildCommit: "race-repair"})
	defer func() { _ = repairer.Shutdown(context.Background()) }()
	repair := func(id string) {
		from := time.Now()
		settled, err := repairer.repairWindowOwner(ctx, "document", id)
		var refusal lastingRefusal
		switch {
		case errors.As(err, &refusal):
			note("repair refused: " + refusal.Error())
		case err != nil:
			note("repair: " + err.Error()[max(0, len(err.Error())-90):])
		case settled:
			note("repaired")
		default:
			note("repair waits")
		}
		mu.Lock()
		repairs[id] = append(repairs[id], span{from, time.Now()})
		mu.Unlock()
	}
	for r := range repairers {
		group.Go(func() {
			for turn := r; repairing.Err() == nil; turn += repairers {
				id := ids[turn%len(ids)]
				if err := spoil(id); err != nil {
					note("spoil: " + err.Error()[max(0, len(err.Error())-90):])
					continue
				}
				repair(id)
			}
		})
	}
	time.Sleep(time.Duration(seconds) * time.Second)
	stopEdits()
	time.Sleep(900 * time.Millisecond)
	stopRepairs()
	group.Wait()
	time.Sleep(time.Second)
	stopServing()
	ordinary.Wait()

	deadline := time.Now().Add(time.Minute)
	for _, id := range ids {
		for {
			var ahead bool
			live, _, err := people.TextWithBlocks(ctx, id)
			if err == nil {
				err = database.Pool.QueryRow(ctx, `select markdown is distinct from $2 from artifact_versions where artifact_id = $1 order by number desc limit 1`, id, live).Scan(&ahead)
			}
			if err == nil && !ahead {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("RACE the last edit of %s does not become a version: %v", id, err)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	if err := people.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	rest(server, "after the race")
	for round := range 20 {
		open := 0
		for id, reason := range membershipReasons(t, database) {
			if reason == "" {
				open++
				repair(id)
			}
		}
		if open == 0 {
			t.Logf("RACE nothing is open after %d rounds of the repair", round)
			break
		}
		rest(server, "after a round of the repair")
	}
	crossed, crossedDocuments := 0, 0
	for id, all := range repairs {
		before := crossed
		for _, r := range all {
			if slices.ContainsFunc(edits[id], func(e span) bool { return e.to.After(r.from) && e.to.Before(r.to) }) {
				crossed++
			}
		}
		if crossed > before {
			crossedDocuments++
		}
	}
	var versions int
	if err := database.Pool.QueryRow(ctx, `select count(*) from artifact_versions`).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	t.Logf("RACE %d versions of %d documents; an edit was committed during %d repairs, on %d documents", versions, len(ids), crossed, crossedDocuments)
	for _, what := range slices.Sorted(func(yield func(string) bool) {
		for k := range answers {
			if !yield(k) {
				return
			}
		}
	}) {
		t.Logf("RACE %6d %s", answers[what], what)
	}
	left := membershipReasons(t, database)
	t.Logf("RACE left on the list: %d %v", len(left), left)
	if wrong := judge(server, "after the race"); wrong != 0 || len(left) != 0 {
		t.Errorf("RACE %d documents have other windows than a fresh pass writes, %d are left on the list", wrong, len(left))
	}
	if answers["edit saved"] < documents || answers["repaired"] < documents || versions < 3*documents || crossed == 0 {
		t.Errorf("RACE one side hardly ran: this run proves little")
	}
}
