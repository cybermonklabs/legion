package main

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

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
}

// listPublicProjects gives what public-projects.sql prints to the reader. It runs as role where that is not empty.
func (c scrubRulesCopy) listPublicProjects(role string) (publicProjects, error) {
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
	query := string(sql)
	if role != "" {
		query = "set role " + role + ";\n" + query + "reset role;\n"
	}
	results, err := conn.Conn().PgConn().Exec(c.Context(), query).ReadAll()
	if err != nil {
		return publicProjects{}, err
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

// TestThePublicProjectsAreReadAsProductionShowsThem reads the file as production prints it. Production has row
// security on both tables with a policy that shows its read login every row; without that policy on
// project_privacy_preparations, the login cannot know which project is being closed, and the query refuses.
// A database with no public project gives a file that vouches for nothing.
func TestThePublicProjectsAreReadAsProductionShowsThem(t *testing.T) {
	t.Parallel()
	c, _ := openProductionCopy(t)
	var login string
	if err := c.database.Pool.QueryRow(t.Context(), `select 'public_projects_' || md5(current_database())`).Scan(&login); err != nil {
		t.Fatal(err)
	}
	c.exec(`create role ` + login + ` nologin nosuperuser nobypassrls`)
	t.Cleanup(func() {
		for _, statement := range []string{`drop owned by ` + login, `drop role ` + login} {
			if _, err := c.database.Pool.Exec(context.Background(), statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
	})
	c.exec(`grant ` + login + ` to current_user with set true, inherit false`)
	c.exec(`grant usage on schema public to ` + login)
	c.exec(`grant select on projects, project_privacy_preparations to ` + login)
	c.exec(`grant execute on function dispatch_request_role() to ` + login)
	for _, table := range []string{"projects", "project_privacy_preparations"} {
		c.exec(`alter table ` + table + ` enable row level security`)
		c.exec(`drop policy if exists dispatch_other_roles on ` + table)
	}
	showAll := func(table string) {
		c.exec(`create policy dispatch_other_roles on ` + table + ` using (not (select public.dispatch_request_role()))`)
	}
	showAll("projects")
	if r, err := c.listPublicProjects(login); err == nil || !strings.Contains(err.Error(), "row security can hide rows") {
		t.Errorf("a login that sees no row of project_privacy_preparations reads %+v, %v, want the query to refuse it", r, err)
	}
	showAll("project_privacy_preparations")
	if r, err := c.listPublicProjects(login); err != nil || !slices.Equal(r.Keys, []string{"OPEN", "PRVB"}) || time.Since(r.ReadAt) > time.Minute {
		t.Errorf("the answer reads as %+v, %v, want OPEN and PRVB, read now", r, err)
	}
	c.exec(`update projects set visibility = 'private'`)
	if r, err := c.listPublicProjects(login); err == nil || !strings.Contains(err.Error(), "names no project") {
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
			public, err := c.listPublicProjects("")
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
		"a true count":       {text: `{"read_at":"2026-12-29T06:00:00Z","public_projects":["OPEN"],"count":1}`},
		"true times":         {text: `{"read_at":"2026-12-29T06:00:00Z","public_projects":["OPEN"],"created_at":{"OPEN":"2026-12-01T06:00:00.5Z"}}`},
		"both, at once":      {text: `{"read_at":"2026-12-29T06:00:00Z","public_projects":["OPEN"],"count":1,"created_at":{"OPEN":"2026-12-29T06:00:00Z"}}`},
		"cut short":          {text: `{"read_at":"2026-12-29T06:00:00Z","public_projects":["OPEN"],"count":2}`, says: "not whole"},
		"a count too low":    {text: `{"read_at":"2026-12-29T06:00:00Z","public_projects":["OPEN","ZULU"],"count":1}`, says: "not whole"},
		"a key, no time":     {text: `{"read_at":"2026-12-29T06:00:00Z","public_projects":["OPEN","ZULU"],"created_at":{"OPEN":"2026-12-01T06:00:00Z"}}`, says: "and no other"},
		"a time, no key":     {text: `{"read_at":"2026-12-29T06:00:00Z","public_projects":["OPEN"],"created_at":{"OPEN":"2026-12-01T06:00:00Z","ZULU":"2026-12-01T06:00:00Z"}}`, says: "and no other"},
		"a key twice":        {text: `{"read_at":"2026-12-29T06:00:00Z","public_projects":["OPEN","OPEN"],"created_at":{"OPEN":"2026-12-01T06:00:00Z","ZULU":"2026-12-01T06:00:00Z"}}`, says: "and no other"},
		"no times":           {text: `{"read_at":"2026-12-29T06:00:00Z","public_projects":["OPEN"],"created_at":{}}`, says: "and no other"},
		"a zero time":        {text: `{"read_at":"2026-12-29T06:00:00Z","public_projects":["ZULU"],"created_at":{"ZULU":"0001-01-01T00:00:00Z"}}`, says: "and no other"},
		"a later time":       {text: `{"read_at":"2026-12-29T06:00:00Z","public_projects":["ZULU"],"created_at":{"ZULU":"2026-12-29T06:00:01Z"}}`, says: "and no other"},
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
		args := append([]string{"-dsn-file", credentialFileAt(t, "dsn", "postgres://user@postgres.ns.svc:5432/dispatch"), "-target", "incluster", "-namespace", "ns", "-public-projects", "public.json"}, tc.mode...)
		_, opts, err := parseCopyCLI(args)
		if tc.takes && (err != nil || opts.PublicProjects != "public.json") {
			t.Errorf("%s reads -public-projects as %q, %v", tc.mode[0], opts.PublicProjects, err)
		}
		if !tc.takes && (err == nil || !strings.Contains(err.Error(), "-public-projects goes with")) {
			t.Errorf("%s with -public-projects ended with %v, want it refused, since nothing there checks the file", tc.mode[0], err)
		}
	}
}
