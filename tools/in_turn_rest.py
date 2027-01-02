import re, sys
root = sys.argv[1] + "/packages/envoy/"
P = root + "internal/dispatch/"
def edit(path, pairs):
    text = open(path).read()
    for old, new in pairs:
        if text.count(old) != 1:
            sys.exit(f"{path}: {text.count(old)} times: {old[:120]}")
        text = text.replace(old, new)
    open(path, "w").write(text)
edit(P + "store/check_run_journal_mirror_migration_test.go", [('\t"testing"\n\t"time"\n', '\t"testing"\n')])
edit(root + "ARCHITECTURE.md", [("  That release locks an attempt's row in `merge_window_post_attempts` first, so each write that changes or deletes an attempt here takes that row first too,",
    "  That release locks such an attempt's row in `merge_window_post_attempts` first, so each write that changes or deletes one here takes that row first too,")])
script = open(sys.argv[2]).read()
a = script.index('edit(P + "mergebot/mergebotgithub/land_writes_budget_test.go"')
b = script.index('\n])\n', a) + 4
exec(script[a:b])
