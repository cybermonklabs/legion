//go:build testhooks

package dependencies_test

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"

	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
	"github.com/sjawhar/envoy/internal/testwait"
)

const crossingSeed, graphSeeds = 14, 40

var drawnKinds = []string{
	"blocked_by", "needs_add", "needs_remove", "a reparent", "a reparent", "a reparent of a root", "a reparent of a root", "an unlink",
	"a create under a parent with blockers", "a create with blockers", "an own priority set", "refuse_open_foreign_children",
	"a close", "an unlink of two children by a state write", "a reopen", "a stop by a move to backlog", "a plan that needs an issue", "an import of a plan that needs an issue",
	"a fold", "the end of an outage", "check_admission",
}

var drawnRoles = []string{"issue", "issue root", "parent", "kept", "added", "removed", "blocker", "source"}

func forest(random *rand.Rand) dependencySeed {
	return planting().then(func(roles dependencyRoles) {
		var earlier []string
		for tree := range 4 {
			own, foreign := roles.elsewhere(string(rune('A'+tree))), roles.elsewhere(string(rune('E'+tree)))
			var names []string
			for place := range 3 {
				name, parent := fmt.Sprintf("tree %d issue %d", tree, place), ""
				if place > 0 {
					parent = names[random.IntN(place)]
				}
				if place == 2 {
					foreign.plant(name, parent)
				} else {
					own.plant(name, parent)
				}
				names = append(names, name)
				if tree > 0 && random.IntN(2) == 0 {
					roles.waits(name, earlier[random.IntN(len(earlier))])
				}
				if tree > 0 && place < 2 && random.IntN(3) == 0 {
					roles.selects(name, apitest.GraphTask("made", issueNeed(roles, earlier[random.IntN(len(earlier))])))
				}
				if random.IntN(5) == 0 {
					roles.set(name, closedIssue)
				}
			}
			earlier = append(earlier, names...)
		}
	})
}

type drawnWrite struct {
	kind    string
	roles   dependencyRoles
	request *http.Request
}

func (roles dependencyRoles) draws(random *rand.Rand) []drawnWrite {
	roles.t.Helper()
	planted := slices.Sorted(maps.Keys(roles.issues))
	writes := make([]drawnWrite, 2+random.IntN(2))
	for i := range writes {
		own := roles
		own.issues = maps.Clone(roles.issues)
		for place, issue := range random.Perm(len(planted))[:len(drawnRoles)] {
			own.issues[drawnRoles[place]] = roles.key(planted[issue])
		}
		writes[i] = drawnWrite{kind: drawnKinds[random.IntN(len(drawnKinds))], roles: own}
		writes[i].prepare(random.IntN(4))
	}
	for i, write := range writes {
		writes[i] = roles.drawn(write.kind, write.roles.issues)
	}
	if random.IntN(3) == 0 {
		copy(writes, roles.crossing(random))
	}
	return writes
}

func (write drawnWrite) prepare(tree int) {
	roles := write.roles
	roles.t.Helper()
	issue := func(tree, place int) string { return roles.key(fmt.Sprintf("tree %d issue %d", tree%4, place)) }
	switch write.kind {
	case "a fold":
		roles.issues["issue root"], roles.issues["issue"], roles.issues["carrier"] = issue(tree, 0), issue(tree, 1), issue(tree+1, 0)
		for _, role := range []string{"issue root", "issue", "carrier"} {
			roles.set(role, `status = 'todo', closed_at = null`)
		}
		roles.inProjectOf("issue").managed()
		roles.send("title the issue", patching("v2", "issue", map[string]any{"title": "Fold this issue"})(roles))
	case "the end of an outage":
		roles.issues["issue"] = issue(tree, 0)
		roles.inProjectOf("issue").joinsOutage("issue")
		roles.waits("added", "issue")
	case "check_admission":
		roles.set("issue", `status = 'todo', closed_at = null, labels = '{legion}'`)
		apitest.SeedExec(roles.t, roles.rig.Database, "the closed blockers of the admission",
			`update issues set `+closedIssue+` where key in (select target_key from issue_links where kind = 'blocked_by' and issue_key = $1)`, roles.key("issue"))
	}
}

func (roles dependencyRoles) drawn(kind string, issues map[string]string) drawnWrite {
	roles.t.Helper()
	roles.issues = issues
	sender := "parent"
	if slices.Contains([]string{"a fold", "the end of an outage", "check_admission"}, kind) {
		sender = "issue"
	}
	return drawnWrite{kind: kind, roles: roles, request: kindNamed(roles.t, kind).request(roles.inProjectOf(sender))}
}

func (roles dependencyRoles) crossing(random *rand.Rand) []drawnWrite {
	roles.t.Helper()
	tree := map[string]string{}
	for name, key := range roles.issues {
		tree[key], _, _ = strings.Cut(name, " issue")
	}
	rows, err := roles.rig.Database.Pool.Query(roles.t.Context(), `
		select waiter.key, blocker.key from issue_links link
		join issues waiter on waiter.key = link.issue_key join issues blocker on blocker.key = link.target_key
		where link.kind = 'blocked_by' and waiter.key = any($1) and waiter.status <> 'done' and blocker.status <> 'done'
		order by waiter.key, blocker.key`, slices.Collect(maps.Values(roles.issues)))
	if err != nil {
		roles.t.Fatal(err)
	}
	waits, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Waiter, Blocker string }])
	if err != nil {
		roles.t.Fatal(err)
	}
	moved := func(issue, parent string) drawnWrite {
		issues := maps.Clone(roles.issues)
		issues["issue"], issues["parent"] = issue, parent
		return roles.drawn("a reparent", issues)
	}
	for _, i := range random.Perm(len(waits)) {
		for _, j := range random.Perm(len(waits)) {
			one, other := waits[i], waits[j]
			apart := map[string]bool{tree[one.Waiter]: true, tree[one.Blocker]: true, tree[other.Waiter]: true, tree[other.Blocker]: true}
			if len(apart) == 4 {
				return []drawnWrite{moved(other.Waiter, one.Blocker), moved(one.Waiter, other.Blocker)}
			}
		}
	}
	return nil
}

func runTogether(t *testing.T, rig *dependencyRig, writes []drawnWrite) []*httptest.ResponseRecorder {
	t.Helper()
	holder := hold(t, rig.Database, statement(`
		select pg_advisory_xact_lock($1::int, hashtext(key)) from (select key from issues where parent_key is null order by hashtext(key)) roots`,
		advisorystore.DependencyTreeLockNamespace))
	running := make([]*writing, len(writes))
	for i, write := range writes {
		running[i] = startSettled(t, rig, write.request)
	}
	holder.release(t)
	answers := make([]*httptest.ResponseRecorder, len(writes))
	for i, write := range running {
		answers[i] = write.answers(t)
	}
	return answers
}

func (roles dependencyRoles) requireNoChildOpenAtItsParentsAcceptance() {
	roles.t.Helper()
	var open []string
	if err := roles.rig.Database.Pool.QueryRow(roles.t.Context(), `
		select coalesce(array_agg(child.key || ' under ' || parent.key), '{}')
		from issues parent join issues child on child.parent_key = parent.key and child.project_key <> parent.project_key
		where parent.project_key like $1 || '%' and parent.status = 'retro' and child.status <> 'done'
		  and not exists (select from events opened where opened.issue_key = child.key
			and (opened.type = 'issue.created' or opened.payload->'changed' ?| array['status', 'parent'])
			and opened.id > (select max(id) from events where issue_key = parent.key and payload->'changed' ? 'status'))`,
		roles.project).Scan(&open); err != nil {
		roles.t.Fatal(err)
	}
	if len(open) != 0 {
		roles.t.Errorf("children of another project were open when their parent was accepted: %v", open)
	}
}

func requireNoDeadlock(t *testing.T, rig *dependencyRig, logged *apitest.LogBuffer) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), rig.Database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	rig.Database.Pool.Close()
	var left string
	defer func() {
		if left != "" {
			t.Logf("the connections that stay open: %s", left)
		}
	}()
	testwait.Eventually(t, "the server's connections to end", func() bool {
		if err := conn.QueryRow(t.Context(), `select coalesce(string_agg(application_name || ' ' || query, E'\n'), '') from pg_stat_activity
			where datname = current_database() and backend_type = 'client backend' and pid <> pg_backend_pid()
				and application_name not in ('dispatch-registry', 'dispatch-test-hooks') and query <> '-- ping'`).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return left == ""
	})
	var deadlocks int
	if err := conn.QueryRow(t.Context(), `select deadlocks from pg_stat_database where datname = current_database()`).Scan(&deadlocks); err != nil {
		t.Fatal(err)
	}
	if deadlocks != 0 {
		t.Errorf("PostgreSQL ended %d deadlocks", deadlocks)
	}
	for line := range strings.Lines(logged.String()) {
		if strings.Contains(line, pgerrcode.DeadlockDetected) {
			t.Errorf("the log holds a deadlock: %s", line)
		}
	}
}

//nolint:paralleltest // it installs the process's default log.
func TestConcurrentGraphWritesKeepItsInvariants(t *testing.T) {
	logged := apitest.CaptureLog(t)
	seeds := make([]uint64, graphSeeds)
	for i := range seeds {
		seeds[i] = uint64(crossingSeed + i)
	}
	seedName := func(seed uint64) string { return fmt.Sprintf("seed %d", seed) }
	var counting sync.Mutex
	drawn, commits := map[string]int{}, map[string]int{}
	rigs := sideBySide(t, seeds, seedName, func(t *testing.T, rig *dependencyRig, _ int, seed uint64) {
		random := rand.New(rand.NewPCG(seed, 0))
		roles := forest(random)(t, rig, fmt.Sprintf("P%d", seed))
		writes := roles.draws(random)
		for i, answer := range runTogether(t, rig, writes) {
			conflict := answer.Code == http.StatusServiceUnavailable && apitest.RefusalCode(answer.Body.Bytes()) == "WRITE_CONFLICT"
			if answer.Code/100 != 2 && answer.Code/100 != 4 && !conflict {
				t.Errorf("%s answered %d %s", writes[i].kind, answer.Code, answer.Body)
			}
			counting.Lock()
			drawn[writes[i].kind]++
			commits[writes[i].kind] += committed([]*httptest.ResponseRecorder{answer})
			counting.Unlock()
		}
		if ring := roles.ring(); len(ring) != 0 {
			t.Errorf("the writes closed a ring: %v", ring)
		}
		roles.requireNoChildOpenAtItsParentsAcceptance()
	})
	t.Logf("drawn %v, committed %v", drawn, commits)
	for _, kind := range drawnKinds {
		if commits[kind] == 0 {
			t.Errorf("%q commits in none of its %d draws, so the seeds say nothing of it", kind, drawn[kind])
		}
	}
	for _, rig := range rigs {
		requireNoDeadlock(t, rig, logged)
	}
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAGraphWriteWithAWeakTreeClosesARing(t *testing.T) {
	rig := newDependencyRig(t)
	commitOnTheMarkAlone(t, rig.Database)
	random := rand.New(rand.NewPCG(crossingSeed, 0))
	roles := forest(random)(t, rig, "WEAK")
	writes := roles.draws(random)
	requests := make([]*http.Request, len(writes))
	for i, write := range writes {
		requests[i] = write.request.WithContext(treelocks.WithTreeShared(write.request.Context(), write.roles.key("parent")))
	}
	first := start(t, rig.Handler, requests[0], appendsEvent)
	testwait.Eventually(t, "the first write to append an event, or to answer", func() bool { return len(first.arrived)+len(first.answer) != 0 })
	raceBeside(t, rig, first, requests[1:])
	if len(roles.ring()) == 0 {
		t.Error("the writes close no ring while each new parent's tree is held shared, so their seed proves nothing about the trees")
	}
}
