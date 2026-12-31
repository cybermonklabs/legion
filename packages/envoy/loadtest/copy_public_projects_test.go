package main

import (
	"encoding/json"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// openProductionCopy is a dump of production in which PRVA was private at the recovery point.
func openProductionCopy(t *testing.T) (scrubRulesCopy, copyOptions) {
	t.Helper()
	c := openScrubRulesCopy(t)
	c.exec(`update projects set visibility = 'private' where key = 'PRVA'`)
	c.exec(`insert into session_titles (session_id, title, titled_at) values ('titled', 'A titled session of the production copy', now())`)
	conn, err := c.database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	now := time.Now().UTC()
	if err := writeRestoreSource(t.Context(), conn.Conn(), copySource{Kind: copySourceDump, SnapshotTime: now.Add(-time.Minute), BuildStartedAt: now}); err != nil {
		t.Fatal(err)
	}
	return c, copyOptions{CopyID: "production", Multiple: 1, PrivateProjects: []string{}, SkipMigrate: true}
}

// TestACopyOfProductionServesPublicProjectsAlone takes a copy at its first start, stopped between two
// tables of its scrub, and finished, and lets PRVB turn private in production. Each command that
// goes on with the copy refuses, before it writes a row, and names no project; so it does with no
// file, and with a project's key in -private-projects. With PRVB public still, each goes on: neither
// a project that production made since nor the one that the scrub replaced stops it, not even once
// every project of the copy is public, as a window needs.
func TestACopyOfProductionServesPublicProjectsAlone(t *testing.T) {
	t.Parallel()
	const multiply, rank, check = "the multiply", "-make-rank-copy", "-check-complete"
	for _, state := range []struct {
		name  string
		modes []string
		reach func(scrubRulesCopy, copyOptions)
	}{
		{"at its first start", []string{multiply, rank}, func(scrubRulesCopy, copyOptions) {}},
		{"stopped between two tables", []string{multiply, rank}, func(c scrubRulesCopy, opts copyOptions) { c.stopAt("issues", opts) }},
		{"finished", []string{multiply, check, rank}, func(c scrubRulesCopy, opts copyOptions) {
			if err := c.run(opts); err != nil {
				c.Fatal(err)
			}
			c.exec(`update projects set visibility = 'public'`)
		}},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			c, opts := openProductionCopy(t)
			opts.PublicProjects = publicProjectsFile(t, time.Now(), "LATER", "OPEN", "PRVB")
			state.reach(c, opts)
			in := func(mode string) copyOptions {
				o := opts
				o.CheckComplete, o.MakeRankCopy = mode == check, mode == rank
				return o
			}
			before := c.dump()
			for _, mode := range state.modes {
				closed, none, keyed := in(mode), in(mode), in(mode)
				closed.PublicProjects = publicProjectsFile(t, time.Now(), "LATER", "OPEN")
				none.PublicProjects = ""
				keyed.PrivateProjects = []string{"PRVB"}
				for says, refused := range map[string]copyOptions{
					": 1; delete this copy":             closed,
					"-public-projects FILE is required": none,
					"-private-projects":                 keyed,
				} {
					err := c.run(refused)
					if err == nil || !strings.Contains(err.Error(), says) {
						t.Errorf("%s ended with %v, want a refusal that says %q", mode, err, says)
						continue
					}
					if says == "-private-projects" && !strings.Contains(err.Error(), "delete this copy") {
						t.Errorf("%s ended with %v, want it to say that the copy is to be deleted", mode, err)
					}
					if strings.Contains(err.Error(), "PRV") {
						t.Errorf("%s names a private project: %v", mode, err)
					}
				}
			}
			if c.dump() != before {
				t.Error("a refused command wrote the database")
			}
			for _, mode := range state.modes {
				err := c.run(in(mode))
				if mode == rank && err != nil && strings.Contains(err.Error(), "the ranking copy is made on a server a DSN names") {
					continue
				}
				if err != nil {
					t.Errorf("%s with every project of the copy public in production ended with %v", mode, err)
				}
			}
		})
	}
}

// TestAProjectWhoseSwitchStandsIsNotAskedOfProduction holds a dump in which PRVB was still public while its switch to
// private stood. The scrub replaces PRVB as it does PRVA, so the copy goes on when production has made it private since.
func TestAProjectWhoseSwitchStandsIsNotAskedOfProduction(t *testing.T) {
	t.Parallel()
	c, _ := openProductionCopy(t)
	c.exec(`insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('PRVB', 1, 'preparing', 'alice', now())`)
	if kept, err := unscrubbedProjects(t.Context(), c.database.Pool); err != nil || !slices.Equal(kept, []string{"OPEN"}) {
		t.Errorf("the copy asks production for %v (%v), want OPEN alone", kept, err)
	}
}

// TestADatabaseOutsideThePodIsProductionsData holds a database that no restore loaded to the same
// file: what filled it is not known.
func TestADatabaseOutsideThePodIsProductionsData(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := requirePublicProjects(t.Context(), database, cloudSQLCopyTarget{}, copyOptions{}, time.Now(), newLogger("copy")); err == nil || !strings.Contains(err.Error(), "-public-projects FILE is required") {
		t.Errorf("a database outside the pod with no file answered %v, want the file required", err)
	}
	if _, err := requirePublicProjects(t.Context(), database, newStoreTestCopyTarget(t, database), copyOptions{}, time.Now(), newLogger("copy")); err != nil {
		t.Errorf("a made-up seed with no file answered %v, want it taken", err)
	}
	listed := copyOptions{AcceptPrivate: acceptedProjects(t, "a test", "SEED1")}
	if _, err := requirePublicProjects(t.Context(), database, newStoreTestCopyTarget(t, database), listed, time.Now(), newLogger("copy")); err == nil || !strings.Contains(err.Error(), "goes with production's data alone") {
		t.Errorf("a made-up seed with -accept-private-projects answered %v, want the flag refused", err)
	}
}

// listPublicProjects gives what public-projects.sql prints to the reader.
func (c scrubRulesCopy) listPublicProjects() (publicProjects, error) {
	c.Helper()
	sql, err := os.ReadFile("public-projects.sql")
	if err != nil {
		c.Fatal(err)
	}
	conn, err := c.database.Pool.Acquire(c.Context())
	if err != nil {
		c.Fatal(err)
	}
	defer conn.Release()
	results, err := conn.Conn().PgConn().Exec(c.Context(), string(sql)).ReadAll()
	if err != nil {
		c.Fatal(err)
	}
	var printed []byte
	for _, result := range results {
		for _, row := range result.Rows {
			printed = append(printed, row[0]...)
		}
	}
	path := filepath.Join(c.TempDir(), "public-projects.json")
	if err := os.WriteFile(path, printed, 0o600); err != nil {
		c.Fatal(err)
	}
	return readPublicProjects(path, time.Now())
}

// TestThePublicProjectsAreReadAsProductionShowsThem reads the file as production prints it. A login that
// sees no project gives a file that vouches for nothing.
func TestThePublicProjectsAreReadAsProductionShowsThem(t *testing.T) {
	t.Parallel()
	c, _ := openProductionCopy(t)
	if r, err := c.listPublicProjects(); err != nil || !slices.Equal(r.Keys, []string{"OPEN", "PRVB"}) || time.Since(r.ReadAt) > time.Minute {
		t.Errorf("the answer reads as %+v, %v, want OPEN and PRVB, read now", r, err)
	}
	c.exec(`update projects set visibility = 'private'`)
	if r, err := c.listPublicProjects(); err == nil || !strings.Contains(err.Error(), "names no project") {
		t.Errorf("the answer with no public project reads as %+v, %v, want it refused", r, err)
	}
}

// TestTheSQLFilesHideAProjectAsTheServerDoes takes one project through each visibility and each order of switches.
// dump-counts.sql and public-projects.sql run on databases that no Dispatch package reaches, so they spell the
// server's condition out, and their answers have to be the server's.
func TestTheSQLFilesHideAProjectAsTheServerDoes(t *testing.T) {
	t.Parallel()
	c := openScrubRulesCopy(t)
	for _, visibility := range []string{"public", "private"} {
		for _, switches := range [][]string{
			nil, {"preparing"}, {"committed"}, {"cancelled"},
			{"preparing", "committed"}, {"preparing", "cancelled"}, {"committed", "cancelled"},
			{"cancelled", "preparing"}, {"cancelled", "committed"},
		} {
			c.exec(`update projects set visibility = $1 where key = 'PRVB'`, visibility)
			c.exec(`delete from project_privacy_preparations`)
			for i, state := range switches {
				c.exec(`insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('PRVB', $1, $2, 'alice', now())`, i+1, state)
			}
			var hidden int64
			if err := c.database.Pool.QueryRow(t.Context(), `select count(*) from projects p where `+store.HiddenProjectSQL).Scan(&hidden); err != nil {
				t.Fatal(err)
			}
			counts, err := countDump(t.Context(), c.database.Pool, nil, log.New(io.Discard, "", 0))
			if err != nil {
				t.Fatal(err)
			}
			if counts.PrivateProjects != hidden {
				t.Errorf("a %s project with the switches %v: dump-counts.sql counts %d projects that are not public, want the server's %d", visibility, switches, counts.PrivateProjects, hidden)
			}
			public, err := c.listPublicProjects()
			if err != nil {
				t.Fatal(err)
			}
			if listed := slices.Contains(public.Keys, "PRVB"); listed != (hidden == 0) {
				t.Errorf("a %s project with the switches %v: public-projects.sql lists it is %t, and the server hides %d projects", visibility, switches, listed, hidden)
			}
		}
	}
}

func TestThePublicProjectsFileHoldsForOneDay(t *testing.T) {
	t.Parallel()
	readAt := time.Date(2026, 12, 29, 6, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		text, says string
		after      time.Duration
	}{
		"at once":            {},
		"after 24 hours":     {after: 24 * time.Hour},
		"past 24 hours":      {after: 24*time.Hour + time.Second, says: "not within the 24 hours before 2026-12-30T06:00:01Z"},
		"before its reading": {after: -time.Second, says: "not within the 24 hours before"},
		"empty":              {text: " ", says: "alone"},
		"cut off":            {text: `{"read_at":"2026-12-29T06:00:00Z","public_projects":["OPEN"`, says: "alone"},
		"no time":            {text: `{"public_projects":["OPEN"]}`, says: "alone"},
		"another field":      {text: `{"read_at":"2026-12-29T06:00:00Z","public_projects":["OPEN"],"ZULU":["YANK"]}`, says: "alone"},
		"a value more":       {text: `{"read_at":"2026-12-29T06:00:00Z","public_projects":["OPEN"]} ["ZULU"]`, says: "alone"},
		"a name, not a key":  {text: `{"read_at":"2026-12-29T06:00:00Z","public_projects":["OPEN","ZULU Yankee"]}`, says: "alone"},
		"no project":         {text: `{"read_at":"2026-12-29T06:00:00Z","public_projects":[]}`, says: "names no project"},
		"no list":            {text: `{"read_at":"2026-12-29T06:00:00Z"}`, says: "names no project"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := publicProjectsFile(t, readAt, "OPEN")
			if tc.text != "" {
				if err := os.WriteFile(path, []byte(tc.text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r, err := readPublicProjects(path, readAt.Add(tc.after))
			switch {
			case tc.says == "" && (err != nil || !slices.Equal(r.Keys, []string{"OPEN"})):
				t.Errorf("the file reads as %+v, %v, want OPEN", r, err)
			case tc.says != "" && (err == nil || !strings.Contains(err.Error(), tc.says)):
				t.Errorf("the file reads as %+v, %v, want a refusal that says %q", r, err, tc.says)
			case tc.says != "" && (strings.Contains(err.Error(), "ZULU") || strings.Contains(err.Error(), "YANK")):
				t.Errorf("the refusal quotes the file: %v", err)
			}
		})
	}
	if _, err := readPublicProjects(filepath.Join(t.TempDir(), "none.json"), readAt); err == nil {
		t.Error("a file that is not there was read")
	}
}

func TestThePublicProjectsGoWithTheModesThatCheckThem(t *testing.T) {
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
		args := append([]string{"-dsn-file", credentialFileAt(t, "dsn", "postgres://user@postgres.ns.svc:5432/dispatch"), "-target", "incluster", "-namespace", "ns"}, tc.mode...)
		_, opts, err := parseCopyCLI(append(slices.Clone(args), "-public-projects", "public.json"))
		if tc.takes && (err != nil || opts.PublicProjects != "public.json") {
			t.Errorf("%s reads -public-projects as %q, %v", tc.mode[0], opts.PublicProjects, err)
		}
		if !tc.takes && (err == nil || !strings.Contains(err.Error(), "-public-projects goes with")) {
			t.Errorf("%s with -public-projects ended with %v, want it refused, since nothing there checks the file", tc.mode[0], err)
		}

		listed := slices.Concat(args, []string{"-accept-private-projects", credentialFileAt(t, "accepted", "SEED1\nSEED2\n")})
		if _, _, err := parseCopyCLI(listed); err == nil || !strings.Contains(err.Error(), "are given together or not at all") {
			t.Errorf("%s with a list and no reason ended with %v, want it refused", tc.mode[0], err)
		}
		listed = append(listed, "-accept-private-reason", "a test")
		_, opts, err = parseCopyCLI(listed)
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

func acceptedProjects(t *testing.T, reason string, keys ...string) *acceptedPrivateProjects {
	t.Helper()
	accepted, err := readAcceptedPrivate(credentialFileAt(t, "accepted", strings.Join(keys, "\n")+"\n"), reason)
	if err != nil {
		t.Fatal(err)
	}
	return accepted
}

func (c scrubRulesCopy) requireNoKeyRefusal(what string, opts copyOptions, says string) {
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

// TestTheListedProjectsStayInACopy lists SEED1, which production has made private since the recovery
// point, and SEED2, which is public still. At its first start, after its scrub alone and finished, the
// copy refuses, before it writes a row and with no key in the message, a third project that turned
// private, a key that the database lacks, the key of a project that the scrub replaces and, once a
// part has run, another list than that part's. With the same list each command goes on, also when
// SEED2 has turned private in between.
func TestTheListedProjectsStayInACopy(t *testing.T) {
	t.Parallel()
	const multiply, rank, check, reason = "the multiply", "-make-rank-copy", "-check-complete", "a test keeps them"
	const another = "another number or reason"
	for _, state := range []struct {
		name  string
		modes []string
		begun bool
		reach func(scrubRulesCopy, copyOptions)
	}{
		{"at its first start", []string{multiply, rank}, false, func(scrubRulesCopy, copyOptions) {}},
		{"after its scrub alone", []string{multiply, rank}, true, func(c scrubRulesCopy, opts copyOptions) {
			opts.ScrubOnly, opts.Multiple, opts.Probe = true, 0, ownServerProbe{pgCopyProbe: pgCopyProbe{pool: c.database.Pool}}
			if err := c.run(opts); err != nil {
				c.Fatal(err)
			}
		}},
		{"finished", []string{multiply, check, rank}, true, func(c scrubRulesCopy, opts copyOptions) {
			if err := c.run(opts); err != nil {
				c.Fatal(err)
			}
			c.exec(`update projects set visibility = 'public'`)
		}},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			c, opts := openProductionCopy(t)
			for _, key := range []string{"SEED1", "SEED2", "SEED3"} {
				writeSmallCopySource(t, c.database, key, 1)
			}
			opts.PublicProjects = publicProjectsFile(t, time.Now(), "LATER", "OPEN", "PRVB", "SEED2", "SEED3")
			opts.AcceptPrivate = acceptedProjects(t, reason, "SEED1", "SEED2")
			state.reach(c, opts)
			in := func(mode string, change func(*copyOptions)) copyOptions {
				o := opts
				o.CheckComplete, o.MakeRankCopy = mode == check, mode == rank
				change(&o)
				return o
			}
			lists := func(reason string, keys ...string) func(*copyOptions) {
				accepted := acceptedProjects(t, reason, keys...)
				return func(o *copyOptions) { o.AcceptPrivate = accepted }
			}
			thirdClosed := publicProjectsFile(t, time.Now(), "LATER", "OPEN", "PRVB", "SEED2")
			everyPublic := publicProjectsFile(t, time.Now(), "LATER", "OPEN", "PRVB", "SEED1", "SEED2", "SEED3")
			type refusal struct {
				what, says string
				change     func(*copyOptions)
			}
			refusals := []refusal{
				{"a third project that turned private", ": 1; delete this copy", func(o *copyOptions) { o.PublicProjects = thirdClosed }},
				{"no list", ": 1; delete this copy", func(o *copyOptions) { o.AcceptPrivate = nil }},
				{"a key that the database lacks", "does not hold under their own keys: 1", lists(reason, "SEED1", "SEED2", "SEED9")},
				{"a project that the scrub replaces", "does not hold under their own keys: 1", lists(reason, "SEED1", "PRVA")},
			}
			if state.begun {
				refusals = append(refusals,
					refusal{"another number of projects", another, lists(reason, "SEED1")},
					refusal{"another reason", another, lists("another test keeps them", "SEED1", "SEED2")},
					refusal{"no list, with every project public again", another, func(o *copyOptions) { o.AcceptPrivate, o.PublicProjects = nil, everyPublic }},
				)
			}
			before := c.dump()
			for _, mode := range state.modes {
				for _, r := range refusals {
					c.requireNoKeyRefusal(mode+" with "+r.what, in(mode, r.change), r.says)
				}
			}
			if c.dump() != before {
				t.Error("a refused command wrote the database")
			}

			secondClosed := publicProjectsFile(t, time.Now(), "LATER", "OPEN", "PRVB", "SEED3")
			for _, mode := range state.modes {
				for _, reading := range []struct {
					file      string
					notPublic int
				}{{secondClosed, 2}, {opts.PublicProjects, 1}} {
					rec, err := copyDatabase(t.Context(), newStoreTestCopyTarget(t, c.database), in(mode, func(o *copyOptions) { o.PublicProjects = reading.file }))
					if mode == rank && err != nil && strings.Contains(err.Error(), "the ranking copy is made on a server a DSN names") {
						continue
					}
					if err != nil {
						t.Fatalf("%s with %d of the two listed projects private in production ended with %v", mode, reading.notPublic, err)
					}
					if mode != multiply {
						continue
					}
					if got := rec.Source.AcceptedPrivateProjects; got == nil || got.Listed != 2 || got.NotPublic == nil || *got.NotPublic != reading.notPublic || got.Reason != reason {
						t.Errorf("the copy's source records %+v of the listed projects, want 2 listed, %d not public and the reason", got, reading.notPublic)
					}
				}
			}
			for _, key := range []string{"SEED1", "SEED2"} {
				var body string
				if err := c.database.Pool.QueryRow(t.Context(), `select body from comments where issue_key = $1`, key+"-1").Scan(&body); err != nil || body != "A comment on the copied issue." {
					t.Errorf("the comment of the listed project %s reads %q, %v in the copy, want it as it was written", key, body, err)
				}
			}
		})
	}
}

// TestTheMultiplyOfAScrubbedCopyMayBringTheFirstList ends a copy after its scrub with no list, and
// SEED1 then turns private in production. The run that multiplies the copy brings a list, which the
// record takes, and from then on another list is refused as it is where the first part had one.
func TestTheMultiplyOfAScrubbedCopyMayBringTheFirstList(t *testing.T) {
	t.Parallel()
	const reason, another = "a test keeps it", "another number or reason"
	c, opts := openProductionCopy(t)
	writeSmallCopySource(t, c.database, "SEED1", 1)
	scrub := opts
	scrub.ScrubOnly, scrub.Multiple, scrub.Probe = true, 0, ownServerProbe{pgCopyProbe: pgCopyProbe{pool: c.database.Pool}}
	scrub.PublicProjects = publicProjectsFile(t, time.Now(), "OPEN", "PRVB", "SEED1")
	if err := c.run(scrub); err != nil {
		t.Fatal(err)
	}

	opts.PublicProjects = publicProjectsFile(t, time.Now(), "OPEN", "PRVB")
	scrub.PublicProjects, scrub.AcceptPrivate = opts.PublicProjects, acceptedProjects(t, reason, "SEED1")
	before := c.dump()
	c.requireNoKeyRefusal("the multiply with no list", opts, ": 1; delete this copy")
	c.requireNoKeyRefusal("the scrub alone, run again with a first list,", scrub, another)
	if c.dump() != before {
		t.Error("a refused command wrote the database")
	}
	opts.AcceptPrivate = scrub.AcceptPrivate
	if err := c.run(opts); err != nil {
		t.Fatalf("the multiply that brings the first list ended with %v", err)
	}
	saved, err := copyProgress{pool: c.database.Pool, copyID: opts.CopyID}.savedRecord(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := saved.Source.AcceptedPrivateProjects; got == nil || got.Listed != 1 || got.NotPublic == nil || *got.NotPublic != 1 || got.Reason != reason {
		t.Errorf("the copy's census records %+v of the first list, want 1 listed, 1 not public and the reason", got)
	}

	c.exec(`update projects set visibility = 'public'`)
	before = c.dump()
	for _, complete := range []bool{false, true} {
		for _, r := range []struct {
			what, says string
			accepted   *acceptedPrivateProjects
		}{
			{"a longer list", another, acceptedProjects(t, reason, "SEED1", "PRVB")},
			{"another reason", another, acceptedProjects(t, "another test keeps it", "SEED1")},
			{"no list", ": 1; delete this copy", nil},
		} {
			second := opts
			second.CheckComplete, second.AcceptPrivate = complete, r.accepted
			c.requireNoKeyRefusal("a later command with "+r.what, second, r.says)
		}
	}
	if c.dump() != before {
		t.Error("a refused command wrote the database")
	}
	opts.CheckComplete = true
	if err := c.run(opts); err != nil {
		t.Errorf("-check-complete with the first list ended with %v", err)
	}
}

func countKeyIn(value any, key, at string, into map[string]int) {
	switch v := value.(type) {
	case map[string]any:
		for name, held := range v {
			if strings.Contains(name, key) {
				into[at+" (a name)"]++
			}
			countKeyIn(held, key, at+"."+strings.ReplaceAll(name, key, "KEY"), into)
		}
	case []any:
		for _, held := range v {
			countKeyIn(held, key, at+"[]", into)
		}
	case string:
		if strings.Contains(v, key) {
			into[at]++
		}
	}
}

// TestNoOutputOfACopyNamesAListedProject makes one copy that lists SEED1, private in production, and
// one of the same database where SEED1 is public and nothing is listed. The key stands in the log, the
// files and the database's records of the first where it stands in those of the second, as a public
// project's key does, and nowhere else.
//
//nolint:paralleltest // copyWithLog replaces the process's os.Stderr.
func TestNoOutputOfACopyNamesAListedProject(t *testing.T) {
	const key, reason = "SEED1", "a test keeps it"
	c, opts := openProductionCopy(t)
	writeSmallCopySource(t, c.database, key, 2)
	twin := storetest.Twin(t, c.database)
	listed, public := opts, opts
	listed.PublicProjects, listed.AcceptPrivate = publicProjectsFile(t, time.Now(), "OPEN", "PRVB"), acceptedProjects(t, reason, key)
	public.PublicProjects = publicProjectsFile(t, time.Now(), "OPEN", "PRVB", key)
	places := func(database *store.Store, opts copyOptions) (map[string]int, string) {
		t.Helper()
		opts.OutDir = t.TempDir()
		_, logged, err := copyWithLog(t, database, opts)
		if err != nil {
			t.Fatalf("%v; it printed:\n%s", err, logged)
		}
		found := map[string]int{"the log": strings.Count(logged, key)}
		records := map[string][]byte{}
		for name, sql := range map[string]string{
			"the progress table": `select jsonb_agg(to_jsonb(p)) from public.loadtest_copy_progress p`,
			"the restore's row":  `select to_jsonb(s) from loadtest_restore.source s`,
		} {
			var raw []byte
			if err := database.Pool.QueryRow(t.Context(), sql).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			records[name] = raw
		}
		files, err := os.ReadDir(opts.OutDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			raw, err := os.ReadFile(filepath.Join(opts.OutDir, file.Name()))
			if err != nil {
				t.Fatal(err)
			}
			if filepath.Ext(file.Name()) == ".json" {
				records[file.Name()] = raw
			} else {
				found[file.Name()] = strings.Count(string(raw), key)
			}
		}
		for name, raw := range records {
			var value any
			if err := json.Unmarshal(raw, &value); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			countKeyIn(value, key, name, found)
		}
		return found, logged
	}
	got, logged := places(c.database, listed)
	want, _ := places(twin, public)
	if !maps.Equal(got, want) {
		t.Errorf("the key of the listed project stands at %v, want it where a public project's key stands, %v", got, want)
	}
	if want[copyRecordFile+".project_spans[].project"] == 0 {
		t.Errorf("premise: %s holds no key of a public project at project_spans: %v", copyRecordFile, want)
	}
	if !strings.Contains(logged, "1 projects listed, 1 of them not public in production") || !strings.Contains(logged, reason) {
		t.Errorf("the log does not say how many projects are listed, how many are not public, and why:\n%s", logged)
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
