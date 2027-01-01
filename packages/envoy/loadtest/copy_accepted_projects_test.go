package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	acceptedMultiply = "the multiply"
	acceptedRank     = "-make-rank-copy"
	acceptedCheck    = "-check-complete"

	acceptedReason     = "a test keeps them"
	anotherListRefused = "another number or reason"
	closedRefused      = ": 1; delete this copy"
)

func acceptedProjects(t *testing.T, reason string, keys ...string) *acceptedPrivateProjects {
	t.Helper()
	accepted, err := readAcceptedPrivate(credentialFileAt(t, "accepted", strings.Join(keys, "\n")+"\n"), reason)
	if err != nil {
		t.Fatal(err)
	}
	return accepted
}

// acceptedCopy is a copy of openProductionCopy's dump with three projects more, each public in the
// dump. opts lists SEED1, which production has made private since, and SEED2, which is public still.
// SEED3 is public and not listed.
type acceptedCopy struct {
	scrubRulesCopy
	opts copyOptions
}

func (c acceptedCopy) in(mode string, change func(*copyOptions)) copyOptions {
	opts := c.opts
	opts.CheckComplete, opts.MakeRankCopy = mode == acceptedCheck, mode == acceptedRank
	change(&opts)
	return opts
}

func (c acceptedCopy) scrubAlone(change func(*copyOptions)) copyOptions {
	return c.in(acceptedMultiply, func(o *copyOptions) {
		o.ScrubOnly, o.Multiple, o.Probe = true, 0, ownServerProbe{pgCopyProbe: pgCopyProbe{pool: c.database.Pool}}
		change(o)
	})
}

func (c acceptedCopy) reading(keys ...string) string {
	c.Helper()
	return publicProjectsFile(c.T, time.Now(), append([]string{"LATER", "OPEN", "PRVB"}, keys...)...)
}

func (c acceptedCopy) refuses(what string, opts copyOptions, says string) {
	c.Helper()
	err := c.run(opts)
	if err == nil || !strings.Contains(err.Error(), says) {
		c.Errorf("%s ended with %v, want a refusal that says %q", what, err, says)
		return
	}
	if strings.Contains(err.Error(), "SEED") || strings.Contains(err.Error(), "PRV") {
		c.Errorf("%s names a project: %v", what, err)
	}
}

// refusesOtherLists gives each command a list or a reading that it has to refuse. begun says that a
// part of the copy has run with the list of opts, which binds each later command.
func (c acceptedCopy) refusesOtherLists(begun bool, modes ...string) {
	c.Helper()
	lists := func(reason string, keys ...string) func(*copyOptions) {
		accepted := acceptedProjects(c.T, reason, keys...)
		return func(o *copyOptions) { o.AcceptPrivate = accepted }
	}
	thirdClosed, everyPublic := c.reading("SEED2"), c.reading("SEED1", "SEED2", "SEED3")
	type refusal struct {
		what, says string
		change     func(*copyOptions)
	}
	refusals := []refusal{
		{"a third project that turned private", closedRefused, func(o *copyOptions) { o.PublicProjects = thirdClosed }},
		{"no list", closedRefused, func(o *copyOptions) { o.AcceptPrivate = nil }},
		{"a key that the database lacks", "does not hold under their own keys: 1", lists(acceptedReason, "SEED1", "SEED2", "SEED9")},
		{"a project that the scrub replaces", "does not hold under their own keys: 1", lists(acceptedReason, "SEED1", "PRVA")},
	}
	if begun {
		refusals = append(refusals,
			refusal{"another number of projects", anotherListRefused, lists(acceptedReason, "SEED1")},
			refusal{"another reason", anotherListRefused, lists("another test keeps them", "SEED1", "SEED2")},
			refusal{"no list, with every project public again", anotherListRefused, func(o *copyOptions) { o.AcceptPrivate, o.PublicProjects = nil, everyPublic }},
		)
	}
	before := c.dump()
	for _, mode := range modes {
		for _, r := range refusals {
			c.refuses(mode+" with "+r.what, c.in(mode, r.change), r.says)
		}
	}
	if c.dump() != before {
		c.Error("a refused command wrote the database")
	}
}

// takesItsList gives each command the list of opts, first with SEED2 private in production as well and
// then with SEED2 public.
func (c acceptedCopy) takesItsList(modes ...string) {
	c.Helper()
	bothClosed := c.reading("SEED3")
	for _, mode := range modes {
		for _, reading := range []struct {
			file      string
			notPublic int
		}{{bothClosed, 2}, {c.opts.PublicProjects, 1}} {
			rec, err := copyDatabase(c.Context(), newStoreTestCopyTarget(c.T, c.database), c.in(mode, func(o *copyOptions) { o.PublicProjects = reading.file }))
			if mode == acceptedRank && err != nil && strings.Contains(err.Error(), "the ranking copy is made on a server a DSN names") {
				continue
			}
			if err != nil {
				c.Fatalf("%s with %d of the two listed projects private in production ended with %v", mode, reading.notPublic, err)
			}
			if mode == acceptedMultiply {
				c.records(rec, reading.notPublic)
			}
		}
	}
}

func (c acceptedCopy) records(rec *copyRecord, notPublic int) {
	c.Helper()
	if got := rec.Source.AcceptedPrivateProjects; got == nil || got.Listed != 2 || got.NotPublic == nil || *got.NotPublic != notPublic || got.Reason != acceptedReason {
		c.Errorf("the copy's source records %+v of the listed projects, want 2 listed, %d not public and the reason", got, notPublic)
	}
}

func (c acceptedCopy) inOneRun() {
	c.refusesOtherLists(false, acceptedMultiply, acceptedRank)
	c.takesItsList(acceptedRank, acceptedMultiply)
	c.exec(`update projects set visibility = 'public'`)
	c.refusesOtherLists(true, acceptedMultiply, acceptedCheck, acceptedRank)
	c.takesItsList(acceptedMultiply, acceptedCheck, acceptedRank)
}

func (c acceptedCopy) inTwoParts() {
	if err := c.run(c.scrubAlone(func(*copyOptions) {})); err != nil {
		c.Fatal(err)
	}
	c.refusesOtherLists(true, acceptedMultiply, acceptedRank)
	c.takesItsList(acceptedMultiply, acceptedRank)
}

func (c acceptedCopy) withItsFirstListInTheSecondPart() {
	everyPublic := c.reading("SEED1", "SEED2", "SEED3")
	if err := c.run(c.scrubAlone(func(o *copyOptions) { o.AcceptPrivate, o.PublicProjects = nil, everyPublic })); err != nil {
		c.Fatal(err)
	}
	before := c.dump()
	c.refuses("the multiply with no list", c.in(acceptedMultiply, func(o *copyOptions) { o.AcceptPrivate = nil }), closedRefused)
	c.refuses("the scrub alone, run again with a first list,", c.scrubAlone(func(*copyOptions) {}), anotherListRefused)
	if c.dump() != before {
		c.Error("a refused command wrote the database")
	}
	c.takesItsList(acceptedMultiply)
	saved, err := copyProgress{pool: c.database.Pool, copyID: c.opts.CopyID}.savedRecord(c.Context())
	if err != nil {
		c.Fatal(err)
	}
	c.records(saved, 2)
	c.exec(`update projects set visibility = 'public'`)
	c.refusesOtherLists(true, acceptedMultiply, acceptedCheck)
	c.takesItsList(acceptedCheck)
}

func addKeyPlaces(value any, key, at string, into map[string]bool) {
	switch v := value.(type) {
	case map[string]any:
		for name, held := range v {
			if strings.Contains(name, key) {
				into[at+" (a name)"] = true
			}
			addKeyPlaces(held, key, at+"."+strings.ReplaceAll(name, key, "KEY"), into)
		}
	case []any:
		for _, held := range v {
			addKeyPlaces(held, key, at+"[]", into)
		}
	case string:
		if strings.Contains(v, key) {
			into[at] = true
		}
	}
}

// namesNoListedProject holds each file and each record of the finished copy to what it says of SEED3:
// a listed key may stand where the key of a public project that no list names stands, and nowhere else.
func (c acceptedCopy) namesNoListedProject() {
	c.Helper()
	records, texts := map[string]any{}, map[string]string{}
	record := func(name string, raw []byte) {
		c.Helper()
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			c.Fatalf("%s: %v", name, err)
		}
		records[name] = value
	}
	for name, sql := range map[string]string{
		"the progress table": `select jsonb_agg(to_jsonb(p)) from public.loadtest_copy_progress p`,
		"the restore's row":  `select to_jsonb(s) from loadtest_restore.source s`,
	} {
		var raw []byte
		if err := c.database.Pool.QueryRow(c.Context(), sql).Scan(&raw); err != nil {
			c.Fatal(err)
		}
		record(name, raw)
	}
	files, err := os.ReadDir(c.opts.OutDir)
	if err != nil {
		c.Fatal(err)
	}
	for _, file := range files {
		raw, err := os.ReadFile(filepath.Join(c.opts.OutDir, file.Name()))
		if err != nil {
			c.Fatal(err)
		}
		if filepath.Ext(file.Name()) == ".json" {
			record(file.Name(), raw)
		} else {
			texts[file.Name()] = string(raw)
		}
	}
	number := regexp.MustCompile(`[0-9]+`)
	places := func(key string) map[string]bool {
		found := map[string]bool{}
		for name, value := range records {
			addKeyPlaces(value, key, name, found)
		}
		for name, text := range texts {
			for line := range strings.Lines(text) {
				if strings.Contains(line, key) {
					found[name+": "+number.ReplaceAllString(strings.ReplaceAll(line, key, "KEY"), "N")] = true
				}
			}
		}
		return found
	}
	public := places("SEED3")
	if !public[copyRecordFile+".project_spans[].project"] || len(texts) == 0 {
		c.Errorf("premise: %s holds no key of a public project at project_spans, or the copy wrote no census: %v", copyRecordFile, public)
	}
	for _, key := range []string{"SEED1", "SEED2"} {
		for place := range places(key) {
			if !public[place] {
				c.Errorf("the key of the listed project %s stands at %s, where no public project's key stands", key, place)
			}
		}
	}
}

// TestTheListedProjectsStayInACopy makes three copies with a list: one in a single run, one whose scrub
// and multiply are two runs, and one whose multiply brings the first list. At its first start, after its
// scrub alone and finished, a copy refuses, before it writes a row and with no key in the message, a
// third project that turned private, a key that the database lacks, the key of a project that the scrub
// replaces and, once a part has run with a list, another list than that part's. With its own list each
// command goes on. The listed projects stand in the copy as they were written, and no log, error, file
// or record of the copy names one where it names no other public project.
//
//nolint:paralleltest // stderrOf replaces the process's os.Stderr for as long as the three copies run.
func TestTheListedProjectsStayInACopy(t *testing.T) {
	source, opts := openProductionCopy(t)
	for _, project := range []struct {
		key    string
		issues int
	}{{"SEED1", 1}, {"SEED2", 1}, {"SEED3", 2}} {
		writeSmallCopySource(t, source.database, project.key, project.issues)
	}
	copies := []struct {
		name     string
		database *store.Store
		run      func(acceptedCopy)
	}{
		{"in one run", storetest.Twin(t, source.database), acceptedCopy.inOneRun},
		{"in two parts", storetest.Twin(t, source.database), acceptedCopy.inTwoParts},
		{"with its first list in the second part", source.database, acceptedCopy.withItsFirstListInTheSecondPart},
	}
	logged := stderrOf(t, func() {
		t.Run("copies", func(t *testing.T) {
			for _, made := range copies {
				t.Run(made.name, func(t *testing.T) {
					t.Parallel()
					c := acceptedCopy{scrubRulesCopy{t, made.database}, opts}
					c.opts.OutDir = t.TempDir()
					c.opts.PublicProjects = c.reading("SEED2", "SEED3")
					c.opts.AcceptPrivate = acceptedProjects(t, acceptedReason, "SEED1", "SEED2")
					made.run(c)
					for _, key := range []string{"SEED1", "SEED2"} {
						var body string
						if err := c.database.Pool.QueryRow(t.Context(), `select body from comments where issue_key = $1`, key+"-1").Scan(&body); err != nil || body != "A comment on the copied issue." {
							t.Errorf("the comment of the listed project %s reads %q, %v in the copy, want it as it was written", key, body, err)
						}
					}
					c.namesNoListedProject()
				})
			}
		})
	})
	for line := range strings.Lines(logged) {
		if strings.Contains(line, "SEED") {
			t.Errorf("the log names a project: %s", line)
		}
	}
	for _, says := range []string{"2 projects listed, 1 of them not public in production", "2 projects listed, 2 of them not public in production", acceptedReason} {
		if !strings.Contains(logged, says) {
			t.Errorf("the log does not say %q", says)
		}
	}
	if t.Failed() {
		t.Logf("the copies printed:\n%s", logged)
	}
}

func TestAMadeUpSeedTakesNoAcceptedProjects(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	listed := copyOptions{AcceptPrivate: acceptedProjects(t, acceptedReason, "SEED1")}
	if _, err := requirePublicProjects(t.Context(), database, newStoreTestCopyTarget(t, database), listed, time.Now(), newLogger("copy")); err == nil || !strings.Contains(err.Error(), "goes with production's data alone") {
		t.Errorf("a made-up seed with -accept-private-projects answered %v, want the flag refused", err)
	}
}

func TestTheAcceptedProjectsGoWithTheModesThatCheckThem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode  []string
		takes bool
	}{
		{[]string{"-multiple", "1", "-private-projects", "none", "-out", t.TempDir()}, true},
		{[]string{"-check-complete", "-copy-id", "production"}, true},
		{[]string{"-make-rank-copy"}, true},
		{[]string{"-drop-rank-copy"}, false},
		{[]string{"-check-target"}, false},
	} {
		listed := slices.Concat([]string{"-dsn-file", credentialFileAt(t, "dsn", "postgres://user@postgres.ns.svc:5432/dispatch"), "-target", "incluster", "-namespace", "ns"}, tc.mode,
			[]string{"-accept-private-projects", credentialFileAt(t, "accepted", "SEED1\nSEED2\n")})
		if _, _, err := parseCopyCLI(listed); err == nil || !strings.Contains(err.Error(), "are given together or not at all") {
			t.Errorf("%s with a list and no reason ended with %v, want it refused", tc.mode[0], err)
		}
		listed = append(listed, "-accept-private-reason", acceptedReason)
		_, opts, err := parseCopyCLI(listed)
		if tc.takes && (err != nil || opts.AcceptPrivate == nil || opts.AcceptPrivate.Listed != 2) {
			t.Errorf("%s reads the list of two projects as %+v, %v", tc.mode[0], opts.AcceptPrivate, err)
		}
		if !tc.takes && (err == nil || !strings.Contains(err.Error(), "-accept-private-projects")) {
			t.Errorf("%s with -accept-private-projects ended with %v, want it refused, since nothing there checks the list", tc.mode[0], err)
		}
		if _, _, err := parseCopyCLI(append(listed, "SEED2")); err == nil || strings.Contains(err.Error(), "SEED") {
			t.Errorf("%s with a project's key behind its flags ended with %v, want a refusal that does not print it", tc.mode[0], err)
		}
	}
}

func TestTheAcceptedProjectsAndTheirReasonAreReadWhole(t *testing.T) {
	t.Parallel()
	const good = "SEED1\nSEED2\n"
	for name, tc := range map[string]struct {
		file, reason, says string
	}{
		"two keys":                     {file: good, reason: "two tests need them"},
		"no last line feed":            {file: "SEED1\nSEED2", reason: "two tests need them"},
		"a longer word that holds one": {file: good, reason: "the reseed12 project"},
		"an empty file":                {reason: "why", says: "empty file"},
		"one blank line":               {file: "\n", reason: "why", says: "empty file"},
		"a blank line":                 {file: "SEED1\n\nSEED2\n", reason: "why", says: "line 2 is no project key"},
		"a carriage return":            {file: "SEED1\r\nSEED2\r\n", reason: "why", says: "line 1 is no project key"},
		"a key in small letters":       {file: "SEED1\nseed2\n", reason: "why", says: "line 2 is no project key"},
		"two keys on a line":           {file: "SEED1,SEED2\n", reason: "why", says: "line 1 is no project key"},
		"a key twice":                  {file: "SEED1\nSEED2\nSEED1\n", reason: "why", says: "line 3 repeats"},
		"no reason":                    {file: good, says: "are given together"},
		"a blank reason":               {file: good, reason: " \t", says: "are given together"},
		"a reason of two lines":        {file: good, reason: "why\nand why", says: "is one line of text"},
		"a reason with a key":          {file: good, reason: "for SEED2", says: "holds a key"},
		"a reason with a small key":    {file: good, reason: "for seed2, agreed", says: "holds a key"},
		"a reason with an issue":       {file: good, reason: "see SEED1-4", says: "holds a key"},
		"a reason with a key inside":   {file: good, reason: "the XSEED1X test", says: "holds a key"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			accepted, err := readAcceptedPrivate(credentialFileAt(t, "accepted", tc.file), tc.reason)
			if tc.says == "" {
				if err != nil || accepted.Listed != 2 || accepted.NotPublic != nil || accepted.Reason != tc.reason || !slices.Equal(accepted.keys, []string{"SEED1", "SEED2"}) {
					t.Errorf("the list reads as %+v, %v, want SEED1 and SEED2 and the reason", accepted, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("the list reads as %+v, %v, want a refusal that says %q", accepted, err, tc.says)
			}
			if strings.Contains(strings.ToUpper(err.Error()), "SEED") {
				t.Errorf("the refusal names a project: %v", err)
			}
		})
	}
	if _, err := readAcceptedPrivate(filepath.Join(t.TempDir(), "SEED1"), "why"); err == nil || !strings.Contains(err.Error(), "names no file that can be read") || strings.Contains(err.Error(), "SEED") {
		t.Errorf("a list that is not there answered %v, want a refusal that does not print what the flag was given", err)
	}
}

func TestASourceWithNoAcceptedProjectsMarshalsAsBefore(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 29, 6, 0, 0, 0, time.UTC)
	restored := at.Add(2 * time.Hour)
	source := copySource{
		Kind: copySourceDump, SnapshotTime: at, BuildStartedAt: at.Add(time.Hour), DumpPrefix: "dumps/test/", ManifestSHA256: "aa", ReleaseLastMigration: "20261217112819",
		SeedDumpSHA256: "bb", SeedManifest: "seed.json", SeedIssue: "SEED1-1", RestoredAt: &restored,
		AcceptedDump: &acceptedDump{SnapshotTime: at, AgeHours: 61.5, Reason: "a test"},
	}
	const before = `{"kind":"dump","snapshot_time":"2026-12-29T06:00:00Z","build_started_at":"2026-12-29T07:00:00Z","dump_prefix":"dumps/test/","manifest_sha256":"aa",` +
		`"release_last_migration":"20261217112819","seed_dump_sha256":"bb","seed_manifest":"seed.json","seed_issue":"SEED1-1","restored_at":"2026-12-29T08:00:00Z",` +
		`"accepted_dump":{"snapshot_time":"2026-12-29T06:00:00Z","age_hours":61.5,"reason":"a test"}}`
	if raw, err := json.Marshal(source); err != nil || string(raw) != before {
		t.Errorf("a source with no accepted projects marshals as %s, %v, want %s", raw, err, before)
	}
	none := 0
	source.AcceptedPrivateProjects = &acceptedPrivateProjects{Listed: 1, NotPublic: &none, Reason: "a test", keys: []string{"SEED1"}}
	after := strings.TrimSuffix(before, "}") + `,"accepted_private_projects":{"listed":1,"not_public":0,"reason":"a test"}}`
	if raw, err := json.Marshal(source); err != nil || string(raw) != after {
		t.Errorf("a source with accepted projects marshals as %s, %v, want %s", raw, err, after)
	}
}
