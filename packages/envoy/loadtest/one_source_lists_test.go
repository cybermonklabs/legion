package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestEachListOfTheOneSourceRunCountsForAFamilyOfTheJudge(t *testing.T) {
	t.Parallel()
	for _, list := range onesource.Lists("somebody@example.invalid") {
		if list.Statement != "" {
			continue
		}
		call := list.Request(onesource.Target{ID: "0197c5a4-1111-7abc-8def-0123456789ab", Who: "somebody@example.invalid"}, onesource.Times{Newest: time.Now(), Since: time.Now()})
		if familyOfRequest(call.Method, strings.Replace(call.Path, "//", "/a-run/", 1)).Family == "" {
			t.Errorf("%s: %s %s is in no family", list.Name, call.Method, call.Path)
		}
	}
}

func TestTheListsCommandEndsWithTheStatusOfItsResult(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	program, ended := file("program", "a server"), time.Now()
	args := []string{"-clone-file", file("clone", "postgres://127.0.0.1:1/nowhere"), "-environment-file", file("environment", "DISPATCH_AGENT_TOKEN=a\nDISPATCH_FILE_SEARCH=all"), "-dir", dir,
		"-head", "fill", "-skip-deletion", "-server", "original=" + program, "-server", "before=" + program, "-server", "fill=" + program}
	for _, want := range []int{0, onesource.PartFailed, onesource.NotJudged} {
		record := filepath.Join(dir, fmt.Sprint("record-", want))
		half := onesource.Record{&onesource.Half{Ended: &ended}, &onesource.Half{Ended: &ended, Result: &onesource.Result{Exit: want, NotPassed: []string{"why"}}}}
		if err := onesource.InFile(record).Write(t.Context(), half); err != nil {
			t.Fatal(err)
		}
		err := runOneSourceLists(append(slices.Clone(args), "-record", record))
		var exit exitStatusError
		if (err == nil) != (want == 0) || want != 0 && (!errors.As(err, &exit) || exit.status != want) {
			t.Errorf("a result with the status %d ends the command with %v", want, err)
		}
	}
}

func TestARequestCountsForTheFamilyOfItsRoute(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ method, path, want string }{
		{"GET", "/api/v2/issues/ACME-12/comments?limit=200", onesource.FamilyName("comments", "read")},
		{"POST", "/api/v1/issues/ACME-12/comments", onesource.FamilyName("comments", "write")},
		{"POST", "/api/v1/issues/ACME-12/comments/", ""},
		{"GET", "/api/v1/nowhere", ""},
	} {
		if got := familyOfRequest(c.method, c.path).Family; got != c.want {
			t.Errorf("%s %s counts for %q; want %q", c.method, c.path, got, c.want)
		}
	}
}

func TestTheProjectsOfACloneHaveToBePublicUntilTheLoadEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	execute := func(statement string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	execute(`insert into projects (key, name, default_assignee, visibility) values ('ONE', 'one', 'a', 'public'), ('TWO', 'two', 'a', 'public'), ('HID', 'hidden', 'a', 'private')`)
	now := time.Now()
	list := func(age time.Duration, keys string) string {
		path := filepath.Join(t.TempDir(), "public.json")
		if err := os.WriteFile(path, fmt.Appendf(nil, `{"read_at": %q, "public_projects": [%s]}`, now.Add(-age).UTC().Format(time.RFC3339), keys), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const both = `"ONE", "TWO"`
	missing := filepath.Join(t.TempDir(), "none.json")
	look := func(list string, ahead time.Duration) error {
		return stillPublic(ctx, db.Pool.Config().ConnConfig.ConnString(), list, now.Add(ahead))
	}
	for _, c := range []struct {
		name  string
		list  string
		ahead time.Duration
		want  error
	}{
		{"a list that names each project", list(time.Hour, both), time.Hour, nil},
		{"a list that is too old before the load ends", list(23*time.Hour, both), 2 * time.Hour, onesource.ErrListTooOld},
		{"no list", missing, time.Hour, onesource.ErrListTooOld},
	} {
		if err := look(c.list, c.ahead); !errors.Is(err, c.want) {
			t.Errorf("%s: %v; want %v", c.name, err, c.want)
		}
	}
	if err := look(list(time.Hour, `"TWO"`), time.Hour); err == nil || err.Error() != onesource.NotPublic(1).Error() {
		t.Errorf("a project that is no longer public gives %v", err)
	}
	execute(`create schema ` + restoreSourceSchema + `; create table ` + restoreSourceSchema + `.source (record jsonb); insert into ` + restoreSourceSchema + `.source values ('{"kind": "` + copySourceSeed + `"}')`)
	if err := look(missing, time.Hour); err != nil {
		t.Errorf("a copy that was made from a seed needs a list: %v", err)
	}
}
