package main

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	builder         = regexp.MustCompile(`^(?:CREATE (?:UNIQUE )?INDEX |\s+ADD CONSTRAINT \S+ PRIMARY KEY )`)
	afterTheUpdates = regexp.MustCompile(`^(?:\s+ADD CONSTRAINT \S+ (CHECK|NOT NULL) |(CREATE TRIGGER) |(CREATE RULE) |.*(FOREIGN KEY) )`)
)

func TestTheRecomputeStatementsFollowTheRunOfIndexes(t *testing.T) {
	t.Parallel()
	list, err := os.ReadFile(filepath.Join("testdata", "post-data.list"))
	if err != nil {
		t.Fatal(err)
	}
	const pgClass, pgConstraint = 1259, 2606
	built := map[catalogRow]uint32{
		{pgClass, 16789}: 16789, {pgConstraint, 16790}: 16789,
		{pgClass, 16791}: 16791,
		{pgClass, 16792}: 16792,
		{pgClass, 16802}: 16802, {pgConstraint, 16803}: 16802,
		{pgClass, 16809}: 16809, {pgConstraint, 16810}: 16809,
	}
	var comments strings.Builder
	for line := range strings.Lines(string(list)) {
		if strings.HasPrefix(line, ";") {
			comments.WriteString(line)
		}
	}
	entries := func(lines ...string) string { return comments.String() + strings.Join(lines, "\n") + "\n" }
	lists, err := splitPostData(string(list)+
		"237; 1255 16439 FUNCTION public late() postgres\n"+
		"3477; 0 0 ACL public FUNCTION late() postgres\n"+
		"2073; 826 16440 DEFAULT ACL public DEFAULT PRIVILEGES FOR TABLES postgres\n", built)
	if err != nil {
		t.Fatalf("splitPostData refuses the list: %v", err)
	}
	if want := entries(
		"3297; 2606 16790 CONSTRAINT public t t_pkey postgres",
		"3298; 1259 16791 INDEX public t_z postgres",
		"3295; 1259 16792 INDEX public t_b postgres",
		"3300; 2606 16803 CONSTRAINT public u u_pkey postgres",
		"3302; 2606 16810 CONSTRAINT public u u_t_unique postgres",
	); lists.builders != want {
		t.Errorf("the builders' list is:\n%s\nwant:\n%s", lists.builders, want)
	}
	if want := entries(
		"3294; 2606 16793 CHECK CONSTRAINT public t t_a_check postgres",
		"3293; 2606 16794 CONSTRAINT public t t_label_not_null postgres",
		"3452; 2618 16797 RULE public t t_keep postgres",
		"3304; 2620 16796 TRIGGER public t t_touch postgres",
		"3303; 2606 16804 FK CONSTRAINT public u u_t_fkey postgres",
		"237; 1255 16439 FUNCTION public late() postgres",
	); lists.rest != want {
		t.Errorf("the other entries' list is:\n%s\nwant:\n%s", lists.rest, want)
	}
	if want := entries("3477; 0 0 ACL public FUNCTION late() postgres"); lists.rights != want {
		t.Errorf("the rights' list is:\n%s\nwant:\n%s", lists.rights, want)
	}
	for _, line := range []string{
		"3294 2606 16793 CHECK CONSTRAINT public t t_a_check postgres",
		"3294; CHECK CONSTRAINT public t t_a_check postgres",
	} {
		if _, err := splitPostData(comments.String()+line+"\n", built); err == nil {
			t.Errorf("splitPostData reads the entry line %q", line)
		}
	}
}

func TestTheCutPutsItsUpdatesBetweenTheIndexBuildersAndEveryOtherEntry(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	for _, row := range []struct {
		name, file string
		after      []string
	}{
		{"a NOT VALID check that sorts before the key, a trigger and a rule",
			"create table a (id integer primary key, at timestamptz not null default now());\n" +
				"create index a_at on a (at);\n" +
				"insert into a (id) values (1), (2);\n" +
				"alter table a add constraint a_at_check check (at < '2001-01-01') not valid;\n" +
				"create function a_refuse() returns trigger language plpgsql as $$ begin raise exception 'a_refuse fired on %', tg_op; end $$;\n" +
				"create trigger a_refuse before update on a for each row execute function a_refuse();\n" +
				"do $do$ begin create rule a_keep as on delete to a do instead nothing; end $do$;\n" +
				"create table b (id integer primary key, a integer not null references a (id));\n" +
				"insert into b (id, a) values (1, 1);\n",
			[]string{"CHECK", "CREATE TRIGGER", "CREATE RULE", "FOREIGN KEY"}},
		{"a NOT NULL constraint that is NOT VALID",
			"create table a (id integer primary key, at timestamptz not null default now());\n" +
				"create index a_at on a (at);\n" +
				"insert into a (id) values (1), (2);\n" +
				"create table c (id integer primary key, label text);\n" +
				"insert into c (id, label) values (1, 'x');\n" +
				"alter table c add constraint c_label_not_null not null label not valid;\n",
			[]string{"NOT NULL"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			set := crafted{"0001_a.up.sql": row.file}
			repo := newScratchRepo(t)
			commit := repo.commit(set)
			repo.setMain(commit)
			out := filepath.Join(t.TempDir(), "baseline.sql")
			if code, _, _ := runCommand(t, cutArgs(server, repo.dir, commit, commit, 1, cutVersion, out)...); code != exitDone {
				t.Fatalf("cut exited %d; want %d", code, exitDone)
			}
			written, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			text := string(written)
			post := strings.Split(text[strings.LastIndex(text, "\nINSERT INTO ")+1:], "\n")
			var updates []int
			for at, line := range post {
				if strings.HasPrefix(line, "UPDATE ") {
					updates = append(updates, at)
				}
			}
			if len(updates) == 0 {
				t.Fatalf("the baseline's post-data holds no UPDATE:\n%s", strings.Join(post, "\n"))
			}
			var builders int
			found := map[string]bool{}
			for at, line := range post {
				if builder.MatchString(line) {
					builders++
					if at > updates[0] {
						t.Errorf("the baseline's post-data builds an index after its first UPDATE: %s", line)
					}
				}
				if made := afterTheUpdates.FindStringSubmatch(line); made != nil {
					found[strings.Join(made[1:], "")] = true
					if at < updates[len(updates)-1] {
						t.Errorf("the baseline's post-data writes this line before its last UPDATE: %s", line)
					}
				}
			}
			if builders != 3 {
				t.Errorf("the baseline's post-data builds %d indexes; want 3: a_pkey, a_at and the other table's key", builders)
			}
			for _, kind := range row.after {
				if !found[kind] {
					t.Errorf("the baseline's post-data holds no %s line; it holds %v", kind, slices.Sorted(maps.Keys(found)))
				}
			}
			migrated(t, server, set.with(crafted{strconv.Itoa(cutVersion) + "_baseline.up.sql": text}))
		})
	}
}
