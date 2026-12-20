package pgmigrate

import (
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// orderSet is the set Named gives of names, which must load.
func orderSet(t *testing.T, names ...string) []Listed {
	t.Helper()
	set, err := Named(names)
	if err != nil {
		t.Fatalf("Named(%q): %v", names, err)
	}
	return set
}

// orderReport is CheckOrder's report over the sets of landed and head, with the clock at fresh.
func orderReport(t *testing.T, landed, head []Listed, fresh time.Time) (*OrderCheck, string) {
	t.Helper()
	check := CheckOrder("dispatch", "this change", "packages/envoy/internal/dispatch/store/migrations", landed, head, fresh, 0)
	var report strings.Builder
	check.Write(&report)
	t.Logf("report:\n%s", report.String())
	return check, report.String()
}

// orderClock is the instant the tests' check reads as now.
var orderClock = time.Date(2026, time.December, 20, 3, 14, 15, 0, time.UTC)

// A migration a change adds whose version does not sort above the newest migration landed before
// it is refused, and the report names both versions, both files and the rename. The case is
// 20261217175329_check_states_sha256_heads, which landed on 2026-12-20 below the newest migration
// of the release before it. The controls: a migration above that version passes, and so does a
// change that adds none.
func TestCheckOrderRefusesAMigrationBelowTheNewestLandedOne(t *testing.T) {
	t.Parallel()
	const newest = "20261219115016_merge_window_code_owners.up.sql"
	landed := orderSet(t, "0001_first.up.sql", newest)
	for name, tc := range map[string]struct {
		added   string
		refused bool
	}{
		"below the newest landed version": {added: "20261217175329_check_states_sha256_heads.up.sql", refused: true},
		"above the newest landed version": {added: "20261220031400_above.up.sql"},
		"nothing added":                   {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			names := []string{"0001_first.up.sql", newest}
			if tc.added != "" {
				names = append(names, tc.added)
			}
			check, report := orderReport(t, landed, orderSet(t, names...), orderClock)
			if len(check.Added) != len(names)-2 {
				t.Fatalf("added %v, want %q", check.Added, tc.added)
			}
			if !tc.refused {
				if len(check.Refused) != 0 || check.Rename != "" {
					t.Fatalf("refused %v and the rename is %q; want neither", check.Refused, check.Rename)
				}
				want := "edited-migrations: dispatch: order: this change adds no migration\n"
				if tc.added != "" {
					want = "this change adds 1 migration; the newest migration landed before it is " + newest + ": 0 refused"
				}
				if !strings.Contains(report, want) {
					t.Errorf("report = %q, want it to say %q", report, want)
				}
				return
			}
			if len(check.Refused) != 1 || check.Refused[0].Name != tc.added {
				t.Fatalf("refused %v, want %s alone", check.Refused, tc.added)
			}
			for _, want := range []string{
				"this change adds 1 migration; the newest migration landed before it is " + newest + ": 1 refused",
				"REFUSED " + tc.added + ": its version 20261217175329 does not sort above 20261219115016, the version of " + newest + ", the newest migration landed before this change",
				"a database that ran " + newest + " applies " + tc.added + " after it, while a fresh database applies it before, so the two apply the migrations in two orders",
				"git mv packages/envoy/internal/dispatch/store/migrations/" + tc.added + " packages/envoy/internal/dispatch/store/migrations/20261220031415_check_states_sha256_heads.up.sql",
			} {
				if !strings.Contains(report, want) {
					t.Errorf("report = %q, want it to say %q", report, want)
				}
			}
		})
	}
}

// A version the landed set already holds is no added migration: the head's file of it is an edit,
// which the edit rules judge, so the order rule passes it however it sorts.
func TestCheckOrderJudgesOnlyTheVersionsTheChangeAdds(t *testing.T) {
	t.Parallel()
	landed := orderSet(t, "20261219115016_newest.up.sql", "20261217175329_older.up.sql")
	check, report := orderReport(t, landed, landed, orderClock)
	if len(check.Added) != 0 || len(check.Refused) != 0 {
		t.Errorf("added %v, refused %v; want neither", check.Added, check.Refused)
	}
	if want := "this change adds no migration"; !strings.Contains(report, want) {
		t.Errorf("report = %q, want it to say %q", report, want)
	}
}

// The rename renames every migration the change adds, not only the refused ones, and keeps their
// order: each takes the second after the one before it, and a rollback script takes its
// migration's version. Here the change adds one migration above the newest landed version and one
// below it, which is refused.
func TestCheckOrderRenamesEveryAddedMigrationKeepingTheirOrder(t *testing.T) {
	t.Parallel()
	landed := orderSet(t, "20261219115016_newest.up.sql")
	head := orderSet(t,
		"20261219115016_newest.up.sql",
		"20261218000000_first.up.sql", "20261218000000_first.down.sql",
		"20261219120000_second.up.sql",
	)
	check, report := orderReport(t, landed, head, orderClock)
	if len(check.Added) != 2 || len(check.Refused) != 1 || check.Refused[0].Name != "20261218000000_first.up.sql" {
		t.Fatalf("added %v, refused %v; want both added and the first refused", check.Added, check.Refused)
	}
	const dir = "packages/envoy/internal/dispatch/store/migrations/"
	want := "git mv " + dir + "20261218000000_first.up.sql " + dir + "20261220031415_first.up.sql" +
		" && git mv " + dir + "20261218000000_first.down.sql " + dir + "20261220031415_first.down.sql" +
		" && git mv " + dir + "20261219120000_second.up.sql " + dir + "20261220031416_second.up.sql"
	if check.Rename != want {
		t.Errorf("rename = %q, want %q", check.Rename, want)
	}
	if !strings.Contains(report, want) {
		t.Errorf("report = %q, want it to hold the rename", report)
	}
}

// A clock that does not read later than the newest landed version, as a machine whose clock is
// behind has, still gives a version above it: the first renamed migration takes the second after
// the newest landed one. Otherwise the rename would print a version the check refuses again.
func TestCheckOrderRenamesAboveTheNewestWhenTheClockIsBehind(t *testing.T) {
	t.Parallel()
	landed := orderSet(t, "20261219115016_newest.up.sql")
	head := orderSet(t, "20261219115016_newest.up.sql", "20261218000000_late.up.sql")
	behind := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	check, _ := orderReport(t, landed, head, behind)
	if want := "20261219115017_late.up.sql"; !strings.Contains(check.Rename, want) {
		t.Errorf("rename = %q, want it to name %s, the second after the newest landed version", check.Rename, want)
	}
}

// In a numbered set, which the broker's is, the rename gives the next numbers above the newest
// landed one, each with its count of digits: that set's guard asks for the next free number on
// main, and a timestamp would break it.
func TestCheckOrderRenamesANumberedSetToTheNextNumbers(t *testing.T) {
	t.Parallel()
	landed := orderSet(t, "0062_person_signin_credentials.up.sql", "0063_oauth_refresh_tokens_redeemable.up.sql")
	head := orderSet(t, "0062_person_signin_credentials.up.sql", "0063_oauth_refresh_tokens_redeemable.up.sql", "0061_late.up.sql")
	check := CheckOrder("broker", "this change", "packages/envoy/internal/cipher/store/migrations", landed, head, orderClock, 0)
	if len(check.Refused) != 1 {
		t.Fatalf("refused %v, want the one migration below the newest", check.Refused)
	}
	const dir = "packages/envoy/internal/cipher/store/migrations/"
	want := "git mv " + dir + "0061_late.up.sql " + dir + "0064_late.up.sql"
	if check.Rename != want {
		t.Errorf("rename = %q, want %q", check.Rename, want)
	}
	var report strings.Builder
	check.Write(&report)
	if line := "to fix this change, give each migration it adds a fresh number, keeping their order: " + want; !strings.Contains(report.String(), line) {
		t.Errorf("report = %q, want it to say %q", report.String(), line)
	}
}

// The rename is pasted into a shell, so a file name the shell would split or expand is one
// single-quoted word in it, a quote inside it included, and a store's own path needs no quotes.
func TestCheckOrderQuotesANameTheShellWouldSplit(t *testing.T) {
	t.Parallel()
	landed := orderSet(t, "20261219115016_newest.up.sql")
	head := orderSet(t, "20261219115016_newest.up.sql", "20261218000000_it's $(true).up.sql")
	check := CheckOrder("dispatch", "this change", "migrations", landed, head, orderClock, 0)
	if want := `git mv 'migrations/20261218000000_it'\''s $(true).up.sql' 'migrations/20261220031415_it'\''s $(true).up.sql'`; check.Rename != want {
		t.Errorf("rename = %s, want %s", check.Rename, want)
	}
}

// A newest landed version wider than a number that names no instant, which migrationid.Check
// refuses in Dispatch's set, still gets a rename the order rule then accepts: the numbers above it,
// rather than the clock, which can sort below it.
func TestCheckOrderRenamesAboveANewestThatNamesNoInstant(t *testing.T) {
	t.Parallel()
	landed := orderSet(t, "20261299000000_month_99.up.sql")
	head := orderSet(t, "20261299000000_month_99.up.sql", "20261218000000_late.up.sql")
	check := CheckOrder("dispatch", "this change", "migrations", landed, head, orderClock, 0)
	if want := "git mv migrations/20261218000000_late.up.sql migrations/20261299000001_late.up.sql"; check.Rename != want {
		t.Errorf("rename = %s, want %s", check.Rename, want)
	}
}

// Two refusals of one run each offer versions above those the one before offered, so the authors
// who each run their rename never meet on one version, in a timestamped set and in a numbered one.
// The first refusal offers its versions from the clock, and Offered is the highest of them.
func TestCheckOrderOffersEachRefusalOfARunVersionsAboveTheLast(t *testing.T) {
	t.Parallel()
	landed := orderSet(t, "20261219115016_newest.up.sql")
	first := CheckOrder("dispatch", "entry a", "migrations", landed,
		orderSet(t, "20261219115016_newest.up.sql", "20261218000001_a.up.sql", "20261218000003_c.up.sql"), orderClock, 0)
	if first.Offered != 20261220031416 {
		t.Fatalf("the first refusal offers up to %d, want 20261220031416: %s", first.Offered, first.Rename)
	}
	second := CheckOrder("dispatch", "entry b", "migrations", landed,
		orderSet(t, "20261219115016_newest.up.sql", "20261218000002_b.up.sql"), orderClock, first.Offered)
	if want := "git mv migrations/20261218000002_b.up.sql migrations/20261220031417_b.up.sql"; second.Rename != want {
		t.Errorf("the second refusal's rename = %s, want %s", second.Rename, want)
	}
	broker := orderSet(t, "0063_oauth_refresh_tokens_redeemable.up.sql")
	numbered := CheckOrder("broker", "entry b", "migrations", broker,
		orderSet(t, "0063_oauth_refresh_tokens_redeemable.up.sql", "0061_late.up.sql"), orderClock, 64)
	if want := "git mv migrations/0061_late.up.sql migrations/0065_late.up.sql"; numbered.Rename != want {
		t.Errorf("a numbered set's second refusal's rename = %s, want %s", numbered.Rename, want)
	}
}

// A set that landed nothing refuses nothing: a store's first migrations sort above no landed one,
// whatever their versions, and the report says so.
func TestCheckOrderRefusesNothingWhereNoMigrationLanded(t *testing.T) {
	t.Parallel()
	head := orderSet(t, "20261220000002_second.up.sql", "20261220000001_first.up.sql")
	check, report := orderReport(t, nil, head, orderClock)
	if len(check.Added) != 2 || len(check.Refused) != 0 {
		t.Errorf("added %v, refused %v; want both added and none refused", check.Added, check.Refused)
	}
	if want := "this change adds 2 migrations, and no migration landed before it: 0 refused"; !strings.Contains(report, want) {
		t.Errorf("report = %q, want it to say %q", report, want)
	}
}

// Named reads a listing of a set's directory: the forward migrations in version order, each with
// its rollback script where the listing holds one, and nothing of any other name, since a
// directory holds a README and the loaders refuse what they must. It refuses a forward migration
// whose name carries no version and two that share one, as Load does.
func TestNamedReadsTheForwardMigrationsOfAListing(t *testing.T) {
	t.Parallel()
	set, err := Named([]string{
		"0010_tenth.up.sql",
		"9_ninth.up.sql",
		"20261219115016_newest.up.sql",
		"20261219115016_newest.down.sql",
		"README.md",
		"0010_tenth.census.sql",
	})
	if err != nil {
		t.Fatalf("Named: %v", err)
	}
	want := []Listed{
		{Version: 9, Name: "9_ninth.up.sql"},
		{Version: 10, Name: "0010_tenth.up.sql"},
		{Version: 20261219115016, Name: "20261219115016_newest.up.sql", DownName: "20261219115016_newest.down.sql"},
	}
	if len(set) != len(want) {
		t.Fatalf("Named gave %v, want %v", set, want)
	}
	for i, migration := range set {
		if migration != want[i] {
			t.Errorf("migration %d = %+v, want %+v", i, migration, want[i])
		}
	}
	_, shared := Named([]string{"0001_first.up.sql", "0001_second.up.sql"})
	_, loaded := Load(fstest.MapFS{
		"migrations/0001_first.up.sql":  &fstest.MapFile{Data: []byte("select 1;\n")},
		"migrations/0001_second.up.sql": &fstest.MapFile{Data: []byte("select 1;\n")},
	}, "migrations")
	if shared == nil || loaded == nil || shared.Error() != loaded.Error() {
		t.Errorf("two files of one version: Named refuses %v and Load %v; want one refusal in the same words", shared, loaded)
	}
	for name, names := range map[string][]string{
		"no version":    {"notes.up.sql"},
		"one version":   {"0001_first.up.sql", "0001_second.up.sql"},
		"version zero":  {"0_zero.up.sql"},
		"not a number":  {"20261219a_newest.up.sql"},
		"a bare suffix": {".up.sql"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if set, err := Named(names); err == nil {
				t.Errorf("Named(%q) = %v, want a refusal", names, set)
			}
		})
	}
}
