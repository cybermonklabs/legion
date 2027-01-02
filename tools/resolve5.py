"""resolve5.py <folder>: put the deletion of the old journal pair onto the repaired head."""
import re
import sys

root = sys.argv[1] + "/packages/envoy/"
S = root + "internal/dispatch/"


def load(p):
    return open(p, encoding="utf-8").read()


def save(p, t):
    if re.search(r"^(<<<<<<<|>>>>>>>)", t, re.M):
        sys.exit("conflict left in " + p)
    open(p, "w", encoding="utf-8").write(t)


def cut(t, pattern, what, new=""):
    t, n = re.subn(pattern, new, t, flags=re.S | re.M)
    if n != 1:
        sys.exit(f"{what}: {n} matches")
    return t


def theirs(t):
    return re.sub(r"^<<<<<<< [^\n]*\n.*?^=======\n(.*?)^>>>>>>> [^\n]*\n", r"\1", t, flags=re.S | re.M)


a = S + "store/advisorystore/"
save(a + "families.go", cut(load(a + "families.go"), r"^\tCheckRunJournal = Row\{\n.*?^\t\}\n", "families"))
save(a + "statements.go", cut(load(a + "statements.go"), r"^\tCheckRunJournalKey [^\n]*\n", "statements"))
save(a + "rows.go", cut(cut(load(a + "rows.go"), r"^\t&CheckRunJournal,\n", "rows"), r'^\t"check_run_journal_lock": [^\n]*\n', "functions"))
t = load(a + "order.go")
i = t.index("// The check-run journal's lock")
print("order comment:\n" + t[i:i + 420])
t = cut(t, r"^\tCheckRunJournal\.Name,\n", "order")
save(a + "order.go", cut(t, r"^// The check-run journal's lock.*?\(mergewindow's reserveCheckWrite\)\.\n", "order comment"))
save(a + "keys_test.go", cut(load(a + "keys_test.go"), r"^\tcase row == &CheckRunJournal:\n.*?(?=^\tcase )", "keys"))

save(root + "ARCHITECTURE.md", theirs(load(root + "ARCHITECTURE.md")))
p = S + "store/check_run_journal_mirror_migration_test.go"
t = theirs(load(p))
for name in ('"strings"', '"github.com/jackc/pgx/v5"', '"context"', '"time"', '"github.com/sjawhar/envoy/internal/testwait"'):
    short = name.strip('"').split("/")[-1].replace("v5", "pgx")
    if name in t and not re.search(r"\b" + short + r"\.", t.split("\n)\n", 1)[1]):
        t = t.replace("\t" + name + "\n", "", 1)
save(p, t)

p = S + "store/testdata/lock_form_migrations.txt"
save(p, load(p).rstrip("\n") + "\n20270102030000_drop_merge_window_verdicts.up.sql\n20270102030001_drop_merge_window_post_attempts.up.sql\n")

p = S + "mergewindow/journal_tables_test.go"
t = load(p)
keep = re.search(r"^func requireWindowRunOfApp\(.*?(?=^type stallAfter struct)", t, re.S | re.M).group(0)
parts = re.split(r"(^<<<<<<< [^\n]*\n.*?^>>>>>>> [^\n]*\n)", t, flags=re.S | re.M)
if len(parts) != 5:
    sys.exit(f"journal_tables_test.go: {len(parts)} parts")
parts[1] = keep + theirs(parts[1])
parts[3] = theirs(parts[3])
t = "".join(parts).replace("requireTheRunOfTheReleaseBeforeKept", "requireTheRunOfNoNamedAppKept")
for name in ('"strings"', '"sync/atomic"', '"github.com/jackc/pgx/v5"', '"slices"', '"context"', '"time"'):
    short = name.strip('"').split("/")[-1].replace("v5", "pgx")
    if not re.search(r"\b" + short + r"\.", t.split(")", 1)[1]):
        t = cut(t, r"^\t" + re.escape(name) + r"\n", name)
t = t.replace('\t"time"\n\n\n', '\t"time"\n\n')
save(p, t)

m = S + "store/migrations/"
p = m + "20270102030000_drop_merge_window_verdicts.up.sql"
save(p, cut(load(p), r"^drop trigger check_run_verdicts_journal_lock [^\n]*\n", "verdicts lock"))
p = m + "20270102030001_drop_merge_window_post_attempts.up.sql"
save(p, cut(load(p), r"^-- The triggers go before the update.*?comes first\.\n", "attempts header",
            '-- The triggers go before the update that takes "mirrored:" off, which would fire them. The journal\'s lock goes with them,\n-- since only writes of an attempt take it.\n'))
