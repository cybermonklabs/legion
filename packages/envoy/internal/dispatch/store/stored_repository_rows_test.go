package store

import (
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storedrowstest"
)

// placedNumbers is, for each relation and each type of event, the number of the subject of every row that was read.
type placedNumbers map[string][]int

func readPlacedNumbers(t *testing.T, tx pgx.Tx, places []string) placedNumbers {
	t.Helper()
	rows, err := tx.Query(t.Context(), storedrowstest.NumbersSQL(places...))
	if err != nil {
		t.Fatal(err)
	}
	read := placedNumbers{}
	var place string
	var number int
	if _, err := pgx.ForEachRow(rows, []any{&place, &number}, func() error {
		read[place] = append(read[place], number)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return read
}

func readPlacedNumbersAs(t *testing.T, tx pgx.Tx, places []string, sight storedrowstest.Sight, viewer bool) placedNumbers {
	t.Helper()
	asReader, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer asReader.Rollback(t.Context())
	if viewer {
		if err := SetViewer(t.Context(), asReader, Viewer{Sees: sight.Projects, EveryProject: sight.EveryProject, Open: sight.Open}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := asReader.Exec(t.Context(), `set local role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	return readPlacedNumbers(t, asReader, places)
}

// rowDifference is a row that a reader gets, or loses, against what the cases say.
type rowDifference struct {
	repo string
	kind storedrowstest.Kind
	gets bool
}

func rowDifferences(world *storedrowstest.World, place string, reader storedrowstest.Reader, public bool, stored, read []int) []rowDifference {
	var want []int
	for _, number := range stored {
		if world.Gets(reader, place, world.Subject(number), public) {
			want = append(want, number)
		}
	}
	var differences []rowDifference
	missing := slices.Clone(want)
	for _, number := range read {
		if at := slices.Index(missing, number); at >= 0 {
			missing = slices.Delete(missing, at, at+1)
			continue
		}
		subject := world.Subject(number)
		differences = append(differences, rowDifference{subject.Repo, subject.Kind, true})
	}
	for _, number := range missing {
		subject := world.Subject(number)
		differences = append(differences, rowDifference{subject.Repo, subject.Kind, false})
	}
	return differences
}

type storedRowsReading struct {
	world  *storedrowstest.World
	public bool
	places []string
}

// problems are the rows that differ for each reader, by place.
func (r storedRowsReading) problems(t *testing.T, tx pgx.Tx, readers ...storedrowstest.Reader) []string {
	t.Helper()
	stored := readPlacedNumbers(t, tx, r.places)
	var problems []string
	for _, reader := range readers {
		sight, viewer := storedrowstest.SightOf(reader, r.public)
		read := readPlacedNumbersAs(t, tx, r.places, sight, viewer)
		for _, place := range r.places {
			for _, difference := range rowDifferences(r.world, place, reader, r.public, stored[place], read[place]) {
				verb := "loses"
				if difference.gets {
					verb = "gets"
				}
				problems = append(problems, fmt.Sprintf("%s, %s: %s %s %s", place, difference.repo, reader, verb, difference.kind))
			}
		}
	}
	return problems
}

func inRolledBack(t *testing.T, database *Store, do func(tx pgx.Tx)) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	do(tx)
}

func ownerExec(t *testing.T, tx pgx.Tx, statement string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// storedRowCopies lends copies of the seeded database. Each part takes one and leaves it as it was, so that the parts run
// beside each other although a change holds locks on what the others read.
type storedRowCopies struct {
	// t is the test that the copies end with, since a part that makes one gives it to the next.
	t      *testing.T
	admin  url.URL
	seeded string
	free   chan *Store
	unmade chan struct{}
}

const storedRowCopyCount = 4

func newStoredRowCopies(t *testing.T, seeded *Store) *storedRowCopies {
	t.Helper()
	copies := &storedRowCopies{t: t, admin: adminDatabaseURL(t), free: make(chan *Store, storedRowCopyCount), unmade: make(chan struct{}, storedRowCopyCount)}
	if err := seeded.Pool.QueryRow(t.Context(), `select current_database()`).Scan(&copies.seeded); err != nil {
		t.Fatal(err)
	}
	seeded.Pool.Close()
	for range storedRowCopyCount {
		copies.unmade <- struct{}{}
	}
	return copies
}

func (c *storedRowCopies) take() *Store {
	select {
	case database := <-c.free:
		return database
	default:
	}
	select {
	case database := <-c.free:
		return database
	case <-c.unmade:
		return openTemplateCopy(c.t, c.admin, c.seeded)
	}
}

// run is a part of t that runs beside the others.
func (c *storedRowCopies) run(t *testing.T, name string, part func(t *testing.T, database *Store)) {
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		database := c.take()
		defer func() { c.free <- database }()
		part(t, database)
	})
}

// The two tests divide the repositories, because Bazel gives a test 60 seconds with its seed.
func TestStoredRepositoryRowsReadAsTheirCasesSay(t *testing.T) {
	t.Parallel()
	testStoredRepositoryRows(t, storedrowstest.OpenRepositories, testOpenRepositoryControls)
}

func TestStoredRowsOfClosedRepositoriesReadAsTheirCasesSay(t *testing.T) {
	t.Parallel()
	testStoredRepositoryRows(t, storedrowstest.ClosedRepositories, testClosedRepositoryControls)
}

func testStoredRepositoryRows(
	t *testing.T, share storedrowstest.Share, controls func(t *testing.T, copies *storedRowCopies, world *storedrowstest.World),
) {
	t.Helper()
	seeded := openTestStore(t)
	world, err := storedrowstest.Seed(t.Context(), seeded.Pool, share)
	if err != nil {
		t.Fatal(err)
	}
	copies := newStoredRowCopies(t, seeded)
	relations := repositoryRowRelations(t)
	besides := slices.DeleteFunc(storedrowstest.Relations(), func(name string) bool { return RowSecurityClasses[name].Class != RowSecurityBeside })
	places := slices.Concat(relations, besides, storedrowstest.EventPlaces())

	copies.run(t, "each relation holds a row of each of its kinds", func(t *testing.T, database *Store) {
		held := slices.DeleteFunc(storedrowstest.Relations(), func(name string) bool {
			return slices.Contains(storedrowstest.BatchRelations, name) || slices.Contains(besides, name)
		})
		if !slices.Equal(held, relations) {
			t.Fatalf("the world holds rows of %v, and these relations take the source rule: %v", held, relations)
		}
		if copied := slices.Sorted(slices.Values(append(slices.Clone(copiedEventTypes), batchEvent))); !slices.Equal(storedrowstest.CopiedEventTypes, copied) {
			t.Fatalf("the world copies rows in %v, and the rules of events name %v", storedrowstest.CopiedEventTypes, copied)
		}
		inRolledBack(t, database, func(tx pgx.Tx) {
			stored := readPlacedNumbers(t, tx, places)
			maps.Copy(stored, readPlacedNumbers(t, tx, storedrowstest.BatchRelations))
			for _, place := range slices.Concat(places, storedrowstest.BatchRelations) {
				held, want := slices.Compact(slices.Clone(stored[place])), world.Held(place)
				if !slices.Equal(held, want) {
					t.Errorf("%s holds rows of %v, want %v", place, held, want)
				}
				if len(held) == 0 && !slices.Contains(storedrowstest.EventPlaces(), place) {
					t.Errorf("%s holds no row in %s", place, share)
				}
			}
		})
	})
	for _, state := range []struct {
		name, statement string
		public          bool
	}{
		{"with HUSH private", "", false},
		{"with every project public", `update projects set visibility = 'public'`, true},
	} {
		copies.run(t, state.name, func(t *testing.T, database *Store) {
			inRolledBack(t, database, func(tx pgx.Tx) {
				if state.statement != "" {
					ownerExec(t, tx, state.statement)
				}
				read := storedRowsReading{world: world, public: state.public, places: places}
				for _, reader := range storedrowstest.Readers {
					t.Run(string(reader), func(t *testing.T) {
						for _, problem := range read.problems(t, tx, reader) {
							t.Error(problem)
						}
					})
				}
			})
		})
	}
	copies.run(t, "no request reads or writes a batch", testBatchesRefuseRequests)
	copies.run(t, "the read-only login", func(t *testing.T, database *Store) {
		testReadLoginOfStoredRows(t, database, slices.Concat(relations, storedrowstest.BatchRelations))
	})
	t.Run("each change is followed", func(t *testing.T) {
		t.Parallel()
		for _, steps := range world.Changes() {
			copies.run(t, steps[0].Name, func(t *testing.T, database *Store) { testStoredRowsFollow(t, database, places, steps) })
		}
	})
	t.Run("controls", func(t *testing.T) {
		t.Parallel()
		controls(t, copies, world)
	})
}

func testBatchesRefuseRequests(t *testing.T, database *Store) {
	refused := func(change string) (faults []string) {
		t.Helper()
		for _, relation := range storedrowstest.BatchRelations {
			for _, statement := range []string{
				"select from public." + relation, "insert into public." + relation + " (repo) values ('acme/request')",
				"update public." + relation + " set repo = repo", "delete from public." + relation,
			} {
				inRolledBack(t, database, func(tx pgx.Tx) {
					if change != "" {
						ownerExec(t, tx, fmt.Sprintf(change, relation))
					}
					sight, _ := storedrowstest.SightOf(storedrowstest.MemberOfHidden, false)
					if err := SetViewer(t.Context(), tx, Viewer{Sees: sight.Projects, EveryProject: sight.EveryProject, Open: sight.Open}); err != nil {
						t.Fatal(err)
					}
					ownerExec(t, tx, `set local role dispatch_app`)
					if _, err := tx.Exec(t.Context(), statement); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
						faults = append(faults, fmt.Sprintf("%s: %v", statement, err))
					}
				})
			}
		}
		return faults
	}
	if faults := refused(""); len(faults) != 0 {
		t.Errorf("a request is not refused with SQLSTATE %s:\n%s", pgerrcode.InsufficientPrivilege, strings.Join(faults, "\n"))
	}
	if faults := refused("grant select on public.%s to dispatch_app"); len(faults) != len(storedrowstest.BatchRelations) {
		t.Errorf("with the right to read given back the check finds %q, want one statement on each of %v", faults, storedrowstest.BatchRelations)
	}
	inRolledBack(t, database, func(tx pgx.Tx) {
		for _, relation := range storedrowstest.BatchRelations {
			ownerExec(t, tx, "grant select on public."+relation+" to dispatch_app")
		}
		sight, _ := storedrowstest.SightOf(storedrowstest.MemberOfHidden, false)
		if read := readPlacedNumbersAs(t, tx, storedrowstest.BatchRelations, sight, true); len(read) != 0 {
			t.Errorf("with the right alone given back a member of both projects reads %v, want no row under the policy", read)
		}
	})
}

// takeReadLogin makes the read-only login where the server has none, and lets the transaction become it.
const takeReadLogin = `do $$ begin
	if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
		create role dispatch_reader nologin nosuperuser nobypassrls;
	end if;
	if not pg_catalog.pg_has_role(current_user, 'dispatch_reader', 'SET') then
		grant dispatch_reader to current_user with set true, inherit false;
	end if;
	if not pg_catalog.pg_has_role('dispatch_reader', 'dispatch_row_limited', 'MEMBER') then
		grant dispatch_row_limited to dispatch_reader;
	end if;
	grant usage on schema public to dispatch_reader;
end $$`

func testReadLoginOfStoredRows(t *testing.T, database *Store, relations []string) {
	inRolledBack(t, database, func(tx pgx.Tx) {
		stored := readPlacedNumbers(t, tx, relations)
		ownerExec(t, tx, takeReadLogin)
		ownerExec(t, tx, `grant select on `+strings.Join(relations, ", ")+` to dispatch_reader`)
		ownerExec(t, tx, `set local role dispatch_reader`)
		read := readPlacedNumbers(t, tx, relations)
		for _, relation := range relations {
			if !slices.Equal(read[relation], stored[relation]) {
				t.Errorf("%s: the read-only login reads %v, want each row, as before: %v", relation, read[relation], stored[relation])
			}
		}
	})
	for _, name := range viewerRepositoryLists {
		inRolledBack(t, database, func(tx pgx.Tx) {
			ownerExec(t, tx, takeReadLogin)
			ownerExec(t, tx, `set local role dispatch_reader`)
			if _, err := tx.Exec(t.Context(), `select public.`+name+`()`); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Errorf("the read-only login runs %s: %v, want SQLSTATE %s", name, err, pgerrcode.InsufficientPrivilege)
			}
		})
	}
}

func testStoredRowsFollow(t *testing.T, database *Store, places []string, steps []storedrowstest.Step) {
	inRolledBack(t, database, func(tx pgx.Tx) {
		for _, step := range steps {
			if step.Visibility != "" {
				step.Statement, step.Args = `update projects set visibility = $1 where key = 'HUSH'`, []any{step.Visibility}
			}
			ownerExec(t, tx, step.Statement, step.Args...)
			ownerExec(t, tx, storedrowstest.SettleClaims)
			read := storedRowsReading{world: step.World, public: step.Public, places: places}
			for _, problem := range read.problems(t, tx, storedrowstest.Sights...) {
				t.Errorf("once %s: %s", step.Name, problem)
			}
		}
	})
}

// A control makes one change against a case. Its place then reads, for its reader, as the cases would say of another
// world, and the check must find that difference and no other.
type storedRowControl struct {
	name, place, change string
	reader              storedrowstest.Reader
	// as is the reader whose sight the control gives reader, where that is another.
	as storedrowstest.Reader
	// kinds, subjects and standings are what the change makes of the rows and the repositories, opens is a repository that
	// the change opens alone, and shows is the row that the control is about.
	kinds     map[storedrowstest.Kind]storedrowstest.Kind
	subjects  map[int]storedrowstest.Kind
	standings map[storedrowstest.Standing]storedrowstest.Standing
	opens     string
	shows     rowDifference
}

func alteredWorld(world *storedrowstest.World, control storedRowControl) *storedrowstest.World {
	kinds, standings := map[int]storedrowstest.Kind{}, map[string]storedrowstest.Standing{}
	for _, subject := range world.Subjects {
		if kind, found := control.kinds[subject.Kind]; found {
			kinds[subject.Number] = kind
		}
	}
	maps.Copy(kinds, control.subjects)
	for repo, standing := range world.Repositories {
		if other, found := control.standings[standing]; found {
			standings[repo] = other
		}
	}
	if control.opens != "" {
		standings[control.opens] = storedrowstest.Shared
	}
	return world.As(kinds, standings)
}

func requireControl(t *testing.T, database *Store, world *storedrowstest.World, control storedRowControl) {
	t.Helper()
	inRolledBack(t, database, func(tx pgx.Tx) {
		if control.change != "" {
			ownerExec(t, tx, control.change)
		}
		as := control.reader
		if control.as != "" {
			as = control.as
		}
		sight, viewer := storedrowstest.SightOf(as, false)
		places := []string{control.place}
		stored, read := readPlacedNumbers(t, tx, places)[control.place], readPlacedNumbersAs(t, tx, places, sight, viewer)[control.place]
		found := rowDifferences(world, control.place, control.reader, false, stored, read)
		altered := alteredWorld(world, control)
		var expected []int
		for _, number := range stored {
			if altered.Gets(as, control.place, altered.Subject(number), false) {
				expected = append(expected, number)
			}
		}
		want := rowDifferences(world, control.place, control.reader, false, stored, expected)
		if !slices.Contains(found, control.shows) {
			t.Errorf("for %s the check does not find the row of %s that the control is about, %+v:\n%+v", control.reader, control.place, control.shows, found)
		}
		for _, difference := range found {
			if !slices.Contains(want, difference) {
				t.Errorf("for %s the check finds a row of %s that the control does not change: %+v", control.reader, control.place, difference)
			}
		}
		for _, difference := range want {
			if !slices.Contains(found, difference) {
				t.Errorf("for %s the check misses a row of %s that the control changes: %+v", control.reader, control.place, difference)
			}
		}
	})
}

// viewerRepositoriesWith defines the two owner-run lists again, with one part of their text changed wherever it stands.
func viewerRepositoriesWith(t *testing.T, part, with string) string {
	t.Helper()
	const define = "create function public."
	lists := viewerRepositoriesSQL()
	if !strings.Contains(lists, part) {
		t.Fatalf("the repository lists do not hold%s", part)
	}
	return strings.ReplaceAll(strings.ReplaceAll(lists, part, with), define, "create or replace function public.")
}

func predicateOf(t *testing.T, relation string) string {
	t.Helper()
	predicate, err := RowSecurityPredicate(RowSecurityClasses, relation, "", requestRowViewer)
	if err != nil {
		t.Fatal(err)
	}
	return predicate
}

func targetsOf(t *testing.T, relation string) string {
	t.Helper()
	predicate, err := RowSecurityTargetPredicate(RowSecurityClasses, relation, "", requestRowViewer)
	if err != nil {
		t.Fatal(err)
	}
	return predicate
}

func policyUsing(relation, predicate string) string {
	return "alter policy " + RowSecurityPolicyName + " on public." + relation + " using (" + predicate + ")"
}

func policyReplacing(t *testing.T, relation, old, with string) string {
	t.Helper()
	predicate := predicateOf(t, relation)
	if !strings.Contains(predicate, old) {
		t.Fatalf("the policy of %s does not hold %s:\n%s", relation, old, predicate)
	}
	return policyUsing(relation, strings.Replace(predicate, old, with, 1))
}

// restampedBy gives the stored rows of relation the keys that they would take from targets.
func restampedBy(t *testing.T, relation string, targets from) string {
	t.Helper()
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	table := classes[relation]
	table.Targets = targets
	classes[relation] = table
	keys, err := RowSecurityExpectedKeys(classes, relation)
	if err != nil {
		t.Fatal(err)
	}
	return `set local session_replication_role = replica;
		update public.` + relation + ` held set target_project_keys = k.key_target_project_keys, source_rule_required = k.key_source_rule_required, words_unread = k.key_words_unread
		from public.` + relation + ` t cross join lateral (` + keys + `) k where held.ctid = t.ctid;
		set local session_replication_role = origin`
}

// claimedAs changes the stored claims of the pull requests of repo.
func claimedAs(repo, set, where string) string {
	var changes strings.Builder
	for _, relation := range []string{"pull_request_items", "delivery_pull_requests", "pull_request_heads"} {
		changes.WriteString("update " + relation + " t set " + set + " from (select number, issue_key, url from pull_request_heads where repo = '" +
			repo + "') h where t.repo = '" + repo + "' and t.number = h.number and " + where + ";\n")
	}
	return changes.String()
}

// linksByTheirAddress counts a link of a pull request only where it is the address of the pull request itself.
const linksByTheirAddress = `
	do $$
	declare
		held constant text := pg_get_functiondef('public.pull_request_item_claims(text, integer)'::regprocedure);
		links constant text := 'from public.issue_external_links l';
	begin
		if strpos(held, links) = 0 then
			raise exception 'the claims of a pull request no longer read its links by %', links;
		end if;
		execute replace(held, links, 'from (select * from public.issue_external_links a where lower(a.url) = ''https://github.com/'' || n.repo || ''/pull/'' || p_number) l');
	end $$;
	select public.refresh_pull_request_item_claims(repo, number) from pull_request_heads`

type (
	rowKinds     = map[storedrowstest.Kind]storedrowstest.Kind
	rowNumbers   = map[int]storedrowstest.Kind
	rowStandings = map[storedrowstest.Standing]storedrowstest.Standing
)

func runStoredRowControls(t *testing.T, copies *storedRowCopies, world *storedrowstest.World, controls []storedRowControl) {
	t.Helper()
	for _, control := range controls {
		copies.run(t, control.name, func(t *testing.T, database *Store) { requireControl(t, database, world, control) })
	}
}

func testClosedRepositoryControls(t *testing.T, copies *storedRowCopies, world *storedrowstest.World) {
	const closed = storedrowstest.ClosedRepo
	links := repositoryNamings[len(repositoryNamings)-1]
	openedByLinks := armsOf(append(slices.Clone(repositoryOpenings), links), func(l repositoryLink) string { return l.names(true) })
	runStoredRowControls(t, copies, world, []storedRowControl{
		{
			name: "without the source rule", place: "deploys", change: policyUsing("deploys", targetsOf(t, "deploys")), reader: storedrowstest.Outsider,
			kinds: rowKinds{storedrowstest.Unread: storedrowstest.Unclaimed}, standings: rowStandings{storedrowstest.Closed: storedrowstest.Shared},
			shows: rowDifference{closed, storedrowstest.NoPullRequest, true},
		},
		{
			name: "where a link to a pull request opens its repository", place: "deploys", reader: storedrowstest.Outsider,
			change: viewerRepositoriesWith(t, seenOpeningArms(), openedByLinks),
			opens:  closed, shows: rowDifference{closed, storedrowstest.NoPullRequest, true},
		},
		{
			name: "where a claimed and linked pull request claims nothing", place: "pull_request_reviews", reader: storedrowstest.LimitedInOpen,
			change:   claimedAs(closed, "item_own_claimed = false", "exists (select from issue_external_links l where l.url = h.url)"),
			subjects: rowNumbers{world.Of(closed, storedrowstest.ClaimsOpenLinkedByOpen).Number: storedrowstest.LinkedByOpen},
			shows:    rowDifference{closed, storedrowstest.ClaimsOpenLinkedByOpen, false},
		},
		{
			name: "where a link counts by its exact address alone", place: "pull_request_reviews", change: linksByTheirAddress, reader: storedrowstest.Outsider,
			kinds: rowKinds{storedrowstest.ClaimsOpenLinkedByHidden: storedrowstest.ClaimsOpen},
			shows: rowDifference{closed, storedrowstest.ClaimsOpenLinkedByHidden, true},
		},
		{
			name: "where an agent's list of HUSH gives it nothing", place: "deploys", reader: storedrowstest.AgentWithHidden, as: storedrowstest.AgentWithNone,
			shows: rowDifference{closed, storedrowstest.ClaimsHidden, false},
		},
	})
	copies.run(t, "without one kind of link", func(t *testing.T, database *Store) {
		requireEachArmCounts(t, database, world, repositoryNamings, false, world.NamedBy)
	})
}

func testOpenRepositoryControls(t *testing.T, copies *storedRowCopies, world *storedrowstest.World) {
	const (
		shared  = storedrowstest.SharedRepo
		reviews = "pull_request_reviews"

		closedRepositories = "(select public." + viewerClosedRepositories + "())"
	)
	eachReadable := rowKinds{}
	for _, subject := range world.Subjects {
		eachReadable[subject.Kind] = storedrowstest.NoPullRequest
	}
	currentHeads := from{secondProjectOf(rowOf("pull_request_heads", "lower(p.repo) = lower(t.repo) and p.head_sha = t.head_sha"))}

	controls := []storedRowControl{
		{
			name: "where a commit is a row of a present head alone", place: "ci_check_runs", change: restampedBy(t, "ci_check_runs", currentHeads), reader: storedrowstest.Outsider,
			kinds: rowKinds{storedrowstest.FormerHeadOfHidden: storedrowstest.NoPullRequest, storedrowstest.FormerHeadOfBoth: storedrowstest.NoPullRequest},
			shows: rowDifference{shared, storedrowstest.FormerHeadOfHidden, true},
		},
		{
			name: "without the item rule", place: reviews, change: policyReplacing(t, reviews, targetsOf(t, reviews), "true"), reader: storedrowstest.Outsider,
			kinds: rowKinds{
				storedrowstest.ClaimsHidden: storedrowstest.ClaimsOpen, storedrowstest.ClaimsOpenLinkedByHidden: storedrowstest.ClaimsOpen,
				storedrowstest.BranchOpenBodyHidden: storedrowstest.ClaimsOpen, storedrowstest.ClaimsHiddenElsewhere: storedrowstest.ClaimsOpen,
				storedrowstest.ClaimsHiddenLinkedByOpen: storedrowstest.ClaimsOpen, storedrowstest.CitesWhatBothLink: storedrowstest.Unclaimed,
				storedrowstest.UnreadLinkedByOpen: storedrowstest.Unread,
			},
			shows: rowDifference{shared, storedrowstest.ClaimsHidden, true},
		},
		{
			name: "where only the stored attribution counts", place: reviews, reader: storedrowstest.Outsider,
			change: claimedAs(shared, "item_claim_issue_keys = array_remove(array[h.issue_key], null), item_own_claimed = h.issue_key is not null", "true"),
			subjects: rowNumbers{
				world.Of(shared, storedrowstest.ClaimsOpenLinkedByHidden).Number: storedrowstest.ClaimsOpen,
				world.Of(shared, storedrowstest.BranchOpenBodyHidden).Number:     storedrowstest.ClaimsOpen,
				world.Of(shared, storedrowstest.ClaimsHiddenElsewhere).Number:    storedrowstest.Unclaimed,
				world.Of(shared, storedrowstest.ClaimsHiddenLinkedByOpen).Number: storedrowstest.ClaimsOpen,
			},
			shows: rowDifference{shared, storedrowstest.BranchOpenBodyHidden, true},
		},
		{
			name: "where unread words count as read", place: reviews, change: policyReplacing(t, reviews, requestRowViewer.HiddenNamedRepositories, "'{}'"), reader: storedrowstest.Outsider,
			kinds: rowKinds{storedrowstest.Unread: storedrowstest.Unclaimed},
			shows: rowDifference{shared, storedrowstest.Unread, true},
		},
		{
			name: "where a deploy is a row of the pull requests that it ships", place: "deploys", reader: storedrowstest.Outsider,
			change: restampedBy(t, "deploys", append(slices.Clone(RowSecurityClasses["deploys"].Targets), secondProjectOf(rowOf("delivery_pull_requests", "p.deploy_id = t.id")))),
			kinds:  rowKinds{storedrowstest.ShipsHidden: storedrowstest.ClaimsHidden},
			shows:  rowDifference{shared, storedrowstest.ShipsHidden, false},
		},
		{
			name: "where one readable pull request admits a list", place: "merge_bot_stagings", reader: storedrowstest.Outsider,
			change: policyReplacing(t, "merge_bot_stagings", ` ?& "target_project_keys"`, ` ?| "target_project_keys" or "target_project_keys" = '{}'`),
			kinds: rowKinds{
				storedrowstest.ListsBothHoldsHidden:     storedrowstest.ClaimsOpen,
				storedrowstest.ClaimsOpenLinkedByHidden: storedrowstest.ClaimsOpen, storedrowstest.BranchOpenBodyHidden: storedrowstest.ClaimsOpen,
				storedrowstest.ClaimsHiddenLinkedByOpen: storedrowstest.ClaimsOpen, storedrowstest.CitesWhatBothLink: storedrowstest.LinkedByOpen,
				storedrowstest.UnreadLinkedByOpen: storedrowstest.Unread,
			},
			shows: rowDifference{shared, storedrowstest.ListsBothHoldsHidden, true},
		},
		{
			name: "where every unread pull request is hidden", place: reviews, change: policyUsing(reviews, "("+predicateOf(t, reviews)+") and not words_unread"), reader: storedrowstest.Outsider,
			kinds: rowKinds{storedrowstest.Unread: storedrowstest.UnreadLinkedByOpen},
			shows: rowDifference{storedrowstest.OpenedRepo, storedrowstest.Unread, false},
		},
		{
			name: "where HUSH closes each repository that it names", place: "deploys", reader: storedrowstest.Outsider,
			change:    policyReplacing(t, "deploys", closedRepositories, requestRowViewer.HiddenNamedRepositories),
			standings: rowStandings{storedrowstest.Shared: storedrowstest.Closed},
			shows:     rowDifference{shared, storedrowstest.NoPullRequest, false},
		},
	}
	for _, kind := range copiedEventTypes {
		place, shows := kind+" on "+storedrowstest.OpenIssue, rowDifference{shared, storedrowstest.ClaimsHidden, true}
		if !slices.Contains(storedrowstest.EventPlaces(), place) {
			place = kind + " on " + storedrowstest.Open
		}
		controls = append(controls, storedRowControl{
			name: "where " + kind + " stands on its issue or project alone", place: place, reader: storedrowstest.Outsider,
			change: policyUsing("events", `case when type = '`+kind+`' then subject_project = any((select public.dispatch_viewer_projects())::text[]) else `+predicateOf(t, "events")+` end`),
			kinds:  eachReadable, shows: shows,
		})
	}
	runStoredRowControls(t, copies, world, controls)

	copies.run(t, "where the event of a batch stands on its project alone", func(t *testing.T, database *Store) {
		inRolledBack(t, database, func(tx pgx.Tx) {
			places := []string{batchEvent + " on " + storedrowstest.Open}
			stored := readPlacedNumbers(t, tx, places)
			sight, _ := storedrowstest.SightOf(storedrowstest.Outsider, false)
			if read := readPlacedNumbersAs(t, tx, places, sight, true); len(stored[places[0]]) == 0 || len(read) != 0 {
				t.Errorf("of %d events the outsider reads %v, want none", len(stored[places[0]]), read)
			}
			ownerExec(t, tx, policyUsing("events", `subject_project = any((select public.dispatch_viewer_projects())::text[])`))
			if read := readPlacedNumbersAs(t, tx, places, sight, true); !slices.Equal(read[places[0]], stored[places[0]]) {
				t.Errorf("without the marker the outsider reads %v, want each event of the project: %v", read, stored)
			}
		})
	})

	copies.run(t, "where a copied event keeps its first targets", func(t *testing.T, database *Store) {
		claim, args, claimed := world.Claim("HUSH-2")
		inRolledBack(t, database, func(tx pgx.Tx) {
			for _, source := range []string{"deploys", "pull_request_items"} {
				ownerExec(t, tx, "alter table "+source+" disable trigger zz_row_security_propagate")
			}
			ownerExec(t, tx, claim, args...)
			ownerExec(t, tx, storedrowstest.SettleClaims)
			reading := storedRowsReading{world: claimed, places: []string{"issue.deployed on " + storedrowstest.OpenIssue}}
			want := []string{fmt.Sprintf("issue.deployed on OPEN-1, %s: %s gets %s", shared, storedrowstest.Outsider, storedrowstest.ClaimsHidden)}
			if problems := reading.problems(t, tx, storedrowstest.Outsider); !slices.Equal(problems, want) {
				t.Errorf("the check finds %q, want %q", problems, want)
			}
		})
	})

	copies.run(t, "without one way of opening", func(t *testing.T, database *Store) {
		requireEachArmCounts(t, database, world, repositoryOpenings, true, world.OpenedBy)
	})
}

// requireEachArmCounts leaves each of links out of the lists in turn, as names of seen or of hidden projects, and requires
// that the outsider's rows of no pull request then change in the repositories of alone, which one link alone names or
// opens, and beside them only in the one that both projects open.
func requireEachArmCounts(t *testing.T, database *Store, world *storedrowstest.World, links []repositoryLink, seen bool, alone map[string]string) {
	t.Helper()
	var changed []string
	for index, link := range links {
		arm := link.names(seen)
		var repositories []string
		inRolledBack(t, database, func(tx pgx.Tx) {
			ownerExec(t, tx, viewerRepositoriesWith(t, arm, "\n\t\tselect null::text where false"))
			sight, viewer := storedrowstest.SightOf(storedrowstest.Outsider, false)
			places := []string{"deploys"}
			stored, read := readPlacedNumbers(t, tx, places)["deploys"], readPlacedNumbersAs(t, tx, places, sight, viewer)["deploys"]
			for _, difference := range rowDifferences(world, "deploys", storedrowstest.Outsider, false, stored, read) {
				if difference.kind == storedrowstest.NoPullRequest && difference.repo != storedrowstest.SharedRepo {
					repositories = append(repositories, difference.repo)
				}
			}
		})
		if len(repositories) == 0 {
			t.Errorf("no row of the world changes without the link of place %d:%s", index, arm)
		}
		changed = append(changed, repositories...)
	}
	slices.Sort(changed)
	if want := slices.Sorted(maps.Keys(alone)); !slices.Equal(changed, want) {
		t.Errorf("the rows of %v change, want each repository that one link alone names or opens: %v", changed, want)
	}
}
