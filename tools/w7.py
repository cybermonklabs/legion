"""w6.py <folder>: the deletion of the old journal pair, on the head whose writes take the rows in turn."""
import os
import re
import sys

root = sys.argv[1] + "/packages/envoy/"
S = root + "internal/dispatch/"
BLOCK = re.compile(r"^<<<<<<< [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n", re.S | re.M)


def load(p):
    return open(p, encoding="utf-8").read()


def save(p, t):
    if re.search(r"^(<<<<<<<|=======|>>>>>>>)", t, re.M):
        sys.exit("conflict left in " + p)
    open(p, "w", encoding="utf-8").write(t)


def cut(t, pattern, what, new=""):
    t, n = re.subn(pattern, lambda m: new, t, flags=re.S | re.M)
    if n != 1:
        sys.exit(f"{what}: {n} matches")
    return t


def theirs(t):
    return BLOCK.sub(lambda m: m.group(2), t)


def unused_imports(t):
    head, body = t.split("\n)\n", 1)
    for name in re.findall(r'^\t"([^"]+)"$', head, re.M):
        short = name.split("/")[-2] if re.fullmatch(r"v\d+", name.split("/")[-1]) else name.split("/")[-1]
        if not re.search(r"\b" + re.escape(short) + r"\.", body):
            head = head.replace(f'\t"{name}"\n', "", 1)
    return re.sub(r"\n\n\n+", "\n\n", head) + "\n)\n" + body


p = sys.argv[1] + "/packages/dispatch/e2e/reset.ts"
t = BLOCK.sub(lambda m: "", load(p))
save(p, re.sub(r'^  "merge_window_(?:verdicts|post_attempts)",\n', "", t, flags=re.M))
for name in ("ARCHITECTURE.md", "internal/dispatch/store/sqlfunctions_generated.go"):
    save(root + name, theirs(load(root + name)))
p = S + "store/testdata/lock_form_migrations.txt"
t = BLOCK.sub(lambda m: m.group(1) + "".join(l + "\n" for l in m.group(2).splitlines() if "_drop_merge_window_" in l), load(p))
lines = t.splitlines()
notes = [l for l in lines if l.startswith("#") or not l.strip()]
save(p, "\n".join(notes + sorted(l for l in lines if l not in notes)) + "\n")

window = S + "mergewindow/"
places = 0
for name in sorted(os.listdir(window)):
    if not name.endswith(".go") or name.endswith("_test.go"):
        continue
    t = theirs(load(window + name))
    t = re.sub(r"^func inTurn\(condition string\) string \{\n.*?^\}\n\n", "", t, flags=re.S | re.M)
    t, n = re.subn(r"where ` ?\+ ?inTurn\(`([^`]*)`\)( ?\+ ?`)?", lambda m: "where " + m.group(1) + ("" if m.group(2) else "`"), t)
    places += n
    if "inTurn" in t:
        sys.exit("inTurn is left in " + name)
    save(window + name, t)
print("places", places)
p = window + "mergewindowtest/harness.go"
save(p, cut(load(p), r"^\th\.Exec\(`create or replace function attempt_out_of_turn\(\).*?execute function attempt_out_of_turn\(\)`\)\n", "harness"))
p = window + "publication_adoption_test.go"
save(p, cut(load(p), r"\n\t\twhere id = any\(\(select check_run_attempts_in_turn\(array\[%d\]\)\)::bigint\[\]\)", "receipt", " where id=%d"))
p = window + "title_patch_test.go"
save(p, cut(load(p), r"where id = any\(\(select check_run_attempts_in_turn\(array\(select id from check_run_post_attempts\n\t\t\twhere repo = \$1 and head_sha = \$2 and not creates_run\)\)\)::bigint\[\]\)",
            "patch", "where repo = $1 and head_sha = $2 and not creates_run"))
p = window + "journal_tables_test.go"
t = load(p)
PRUNES = "func TestTheWindowPrunesItsRowsOfClosedHeadsInBothJournals("


def ours(m):
    mine, other = m.groups()
    if PRUNES in mine:
        return mine[:mine.rindex(PRUNES)] + other
    return mine + other if m.start() < t.index("\n)\n") else other


t = BLOCK.sub(ours, t)
t = cut(theirs(t), r"^type beforeStatement struct \{\n.*?^func TestARecoveryKeepsTheReceiptThatItWaitedFor\(.*?^\}\n\n", "the recovery's test")
for name in ("TestARefusedChangeOfARunOfTheReleaseBeforeStoresItsApp", "TestAStallWhileTheWindowStoresAnAnswerPostsNothingTwice"):
    if f"func {name}(" not in t:
        sys.exit("lost " + name)
save(p, unused_imports(t))
p = S + "store/check_run_journal_mirror_migration_test.go"
save(p, unused_imports(theirs(load(p))))

p = S + "store/migrations/20270102030001_drop_merge_window_post_attempts.up.sql"
t = cut(load(p), r"^-- The triggers go before the update.*?attempt take it\.\n", "header",
        """-- The triggers go before the update that takes "mirrored:" off, which would fire them.
--
-- The release before this one calls check_run_attempts_in_turn before each write of an attempt, to lock the row of the
-- table that goes here. The function stays for that release and only returns its argument.
""")
t = cut(t, r"^drop trigger check_run_post_attempts_journal_lock [^\n]*\n", "trigger")
t = cut(t, r"^-- squawk-ignore ban-drop-function\ndrop function public\.check_run_journal_lock\(\);\n", "lock",
        "create or replace function public.check_run_attempts_in_turn(ids bigint[]) returns bigint[] language sql as $$ select ids $$;\n")
save(p, t)
