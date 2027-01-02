# resolve.py <clone>: the join of #22534 into #22929. It stops at a conflict that it does not know.
import re, subprocess, sys
root = sys.argv[1]; P = root + "/packages/envoy/internal/dispatch/store/"
HUNK = re.compile(r"<<<<<<< [^\n]*\n(.*?)(?:\|\|\|\|\|\|\| [^\n]*\n(.*?))?=======\n(.*?)>>>>>>> [^\n]*\n", re.S)
def solve(name, *answers):
    text = open(P + name).read(); left = list(answers)
    if "<<<<<<< " not in text: print("no conflict left in", name); return
    def one(m):
        if not left: sys.exit(f"{name}: more conflicts than known")
        return left.pop(0)(m.group(1), m.group(3))
    text = HUNK.sub(one, text)
    if left: sys.exit(f"{name}: fewer conflicts than known")
    open(P + name, "w").write(text); print("solved", name)
def swap(name, old, new, times=1):
    text = open(P + name).read()
    if text.count(old) != times: sys.exit(f"{name}: {text.count(old)} times, want {times}: {old[:80]!r}")
    open(P + name, "w").write(text.replace(old, new))
def need(text, *parts):
    for part in parts:
        if part not in text: sys.exit(f"a conflict has another text than known, it lacks {part!r}")
    return text
open_files = subprocess.run(["git", "-C", root, "ls-files", "-u", "--", P], check=True, capture_output=True, text=True).stdout
open_files = sorted({line.split("\t")[1] for line in open_files.splitlines()} - {P[len(root) + 1:] + "key_fill_leaves_kept_decisions_test.go", P[len(root) + 1:] + "key_fill_leaves_thread_follows_test.go"})
subprocess.run(["git", "-C", root, "checkout", "--conflict=merge", "--", *open_files], check=True)
ours = lambda *parts: lambda a, b: need(a, *parts)
theirs = lambda *parts: lambda a, b: need(b, *parts)

def readme(a, b):
    need(a, "for `decision_keeps`, whose step an older server can add again"); need(b, "a table that `RetireSearchUpkeep` dropped")
    lines = b.splitlines(True)[:-1]
    return "".join(lines) + ("It does the same for a table that a server drops while it serves (`retiredUpkeepSteps`), once it is gone, "
        "and for `comment_thread_follows` and `decision_keeps`, whose steps an older server can add again.\n")
solve("README.md", readme)
swap("README.md", "`stampsOfGoneTables`", "`stampsOfDroppedTables`")

solve("key_fill.go", lambda a, b: need(a, '"decision_keeps"))').replace('"decision_keeps"))', '"comment_thread_follows", "decision_keeps"))'))
swap("key_fill.go", """		where done_at is null and (table_name = any($1::text[]) or table_name = any($2::text[]) and to_regclass('public.' || table_name) is null)`, leaving, retired); err != nil {""",
     """		where table_name = any($1::text[]) and done_at is null`, leaving); err != nil {""")

solve("migration_locks_test.go", lambda a, b: need(a, "20270102062302") + "\t\t},\n" + need(b, "20270102085125"))
solve("row_security_comment_acts_migrations.go", theirs("beforeCommentActs(RowSecurityClasses)"))
if "leftThrough(source" in open(P + "row_security_agreements.go").read():
    swap("row_security_agreements.go", "beforeCommentActs(leftThrough(source, \"\"))", "beforeCommentActs(source)")
if "onePlan: agreements" in open(P + "row_security_agreements.go").read():
    swap("row_security_agreements.go", "		Class: RowSecurityProject, Parents: from{askOf(\"ask_id\")}, Surface: \"content\", Activated: true,\n		onePlan: agreements.onePlan, primaryKeyRead: agreements.primaryKeyRead,\n",
         "		GeneratorMarks: agreements.GeneratorMarks, Class: RowSecurityProject, Parents: from{askOf(\"ask_id\")}, Surface: \"content\", Activated: true,\n")
def content(a, b):
    need(a, '"comment_thread_follows", '); need(b, '"decision_keeps", ')
    return a.replace('"comment_thread_follows", ', "")
solve("row_security_content.go", content)
solve("row_security_direct_posts_migrations.go", ours("standingContentTables(classes RowSecurityList)"))
swap("row_security_direct_posts_migrations.go", "beforeClosedRows(withLeftTables(classes, droppedTables))", "beforeClosedRows(classes)")
solve("row_security_generated_functions_test.go", theirs("stampsADroppedTable"))
def dropped(a, b):
    entry = re.search(r'\t"decision_keeps": \{\n.*?\n\t\},\n', need(a, "onePlan: true, primaryKeyRead: true"), re.S).group(0)
    entry = entry.replace("LockOrder: 2800, onePlan: true, primaryKeyRead: true,", "LockOrder: 2800,").replace("\t\tClass:", "\t\tGeneratorMarks: GeneratorMarks{onePlan: true, primaryKeyRead: true},\n\t\tClass:", 1)
    lines = need(b, '"comment_thread_follows"').splitlines(True)
    at = next(i for i, line in enumerate(lines) if line.startswith('\t"comment_thread_follows"')) + 1
    return "".join(lines[:at]) + entry + "".join(lines[at:])
solve("row_security_migrations.go", dropped)
solve("row_security_one_plan.go", theirs("stampsOfDroppedTables"))
swap("row_security_one_plan.go", '\nvar stampsOfGoneTables = []string{"answer_agreements_row_security_stamp()", "decision_keeps_row_security_stamp()"}\n', "")
swap("row_security_one_plan.go", '"answer_agreements_row_security_stamp()", "comment_thread_follows_row_security_stamp()"}',
     '"answer_agreements_row_security_stamp()", "comment_thread_follows_row_security_stamp()", "decision_keeps_row_security_stamp()"}')
solve("row_security_reply_previews_migrations.go", ours("beforeAgreements(source)"))
solve("row_security_stamp_comparison_test.go", theirs("stampsADroppedTable"))
solve("testdata/lock_form_migrations.txt", lambda a, b: a + b)
for gone in ("key_fill_leaves_kept_decisions_test.go", "key_fill_leaves_thread_follows_test.go"):
    subprocess.run(["git", "-C", root, "rm", "-q", "-f", "--ignore-unmatch", P + gone], check=True)
subprocess.run(["gofmt", "-l", "-w", P], check=True)
for name in open_files: print(name.rsplit("/", 1)[1], "has markers" if re.search(r"^(<<<<<<<|=======$|>>>>>>>)", open(root + "/" + name).read(), re.M) else "ok")

# The tests of the two gone tables go with them. What they showed of endStepsOfLeavingTables stays, with a table that leaves in the test.
name = "key_fill_leaving_test.go"
swap(name, '''func TestTheKeyFillPassesByATableThatLeavesIt(t *testing.T) {
	t.Parallel()
	const leaving = "comment_mentions"
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	table := classes[leaving]
	table.Leaving = "29990101000000_mentions_leave_the_key_fill"
	classes[leaving] = table
''', '''func classesThatLeave(leaving string) RowSecurityList {
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	table := classes[leaving]
	table.Leaving = "29990101000000_leaves_the_key_fill"
	classes[leaving] = table
	return classes
}

func TestTheKeyFillPassesByATableThatLeavesIt(t *testing.T) {
	t.Parallel()
	const leaving = "comment_mentions"
	classes := classesThatLeave(leaving)
''')
swap(name, '''	if err := db.fillKeys(t.Context(), discardLog, classes, classes.keyFills()); err != nil {
		t.Fatalf("fill the keys behind a restore: %v", err)
	}
	if left, err := keyFillsLeft(t.Context(), db.Pool); err != nil || len(left) != 0 {
		t.Errorf("behind a restore the key fill leaves %q (%v), want nothing", left, err)
	}
}
''', '''	for _, when := range []struct{ name, statement string }{
		{"behind a restore", `update key_fills set next_block = 0, stale = 0, done_at = null`},
		{"once an older server began the gone tables", `insert into key_fills (table_name, started_at) values ('comment_thread_follows', now()), ('decision_keeps', now())`},
	} {
		changeRow(t, db, when.statement)
		if err := db.fillKeys(t.Context(), discardLog, classes, classes.keyFills()); err != nil {
			t.Fatalf("fill the keys %s: %v", when.name, err)
		}
		if left, err := keyFillsLeft(t.Context(), db.Pool); err != nil || len(left) != 0 {
			t.Errorf("%s the key fill leaves %q (%v), want nothing", when.name, left, err)
		}
	}
}

func TestTheKeyFillWaitsForNoRowOfATableThatLeftIt(t *testing.T) {
	t.Parallel()
	const leaving = "comment_mentions"
	classes := classesThatLeave(leaving)
	database := openTestStore(t)
	waiting := func() string {
		t.Helper()
		return readText(t, database, `select coalesce(waits_for, 'nothing') from key_fill_control`)
	}
	note := func(migration bool, tables ...string) string {
		t.Helper()
		changeRow(t, database, `update key_fill_control set waits_for = null`)
		for _, table := range tables {
			if err := database.waitForRow(t.Context(), &unfinishedRowError{table: table, row: "(4,5) of " + table, reason: "a reason"}, table); err != nil {
				t.Fatal(err)
			}
			if noted := waiting(); !strings.Contains(noted, waitsForRowOf+table+", (4,5)") {
				t.Fatalf("the key fill waits for %q, want a row of %s in it", noted, table)
			}
		}
		if migration {
			changeRow(t, database, `update key_fill_control set waits_for = concat_ws(E'\\n', $1::text, waits_for)`, waitsForMigration)
		}
		return waiting()
	}
	for _, test := range []struct {
		name          string
		tables, stays []string
	}{
		{"beside a row of another table", []string{leaving, "comments"}, []string{"comments"}},
		{"alone", []string{leaving}, nil},
		{"and is gone", []string{"comment_thread_follows", "comments", "decision_keeps"}, []string{"comments"}},
		{"not at all", []string{"comments"}, []string{"comments"}},
	} {
		for _, migration := range []bool{false, true} {
			want := note(migration, test.stays...)
			note(migration, test.tables...)
			if err := database.fillKeys(t.Context(), discardLog, classes, nil); err != nil {
				t.Fatal(err)
			}
			if waits := waiting(); waits != want {
				t.Errorf("with a row of a table that left %s, and a migration %t, the key fill waits for %q, want %q", test.name, migration, waits, want)
			}
		}
	}
}
''')
swap(name, "	changeRow(t, db, `update key_fills set next_block = 0, stale = 0, done_at = null`)\n	for _, when", "	for _, when")
subprocess.run(["gofmt", "-l", P + name], check=True)
import os
D = P + "testdata/lock_form_migrations.d/"
if os.path.isdir(D):
    lines = open(P + "testdata/lock_form_migrations.txt").read().splitlines(True)
    mine = [line for line in lines if "_agreements_old_places_cut.up.sql" in line or "_drop_decision_keeps.up.sql" in line]
    for line in mine: open(D + line.strip(), "w").close()
    open(P + "testdata/lock_form_migrations.txt", "w").write("".join(line for line in lines if line not in mine))
    here = sorted(name for name in os.listdir(D) if "_agreements_old_places_cut" in name or "_drop_decision_keeps" in name)
    print("lock forms of mine:", here)
    if len(here) != 2: sys.exit("want two lock forms of mine")
