#!/usr/bin/env python3
"""The final launcher tests, the code before this fix against them, then the controls: each removes one rule and must turn its test red."""
import json, os, re, subprocess, sys, tempfile

DAEMON = os.getcwd() + "/packages/daemon"
KEEPER = DAEMON + "/internal/launcher/claude.go"
BEFORE = os.getcwd() + "/scripts/scratch-s6d-before.go.txt"
HERE = tempfile.mkdtemp(prefix="controls.")
LISTS = "TestAClaudeSaveKeeps|TestAClaudeSaveThatWaits|TestAClaudeResumeRestoresNoList|TestAClaudeSessionKeeps"
FIRST = "\tif f.stopped || f.path == \"\" {\n\t\treturn true\n"
MOVED = "nothing of it is overwritten\", f.path, err)\n\t\treturn true\n"
CONTROLS = [
    ("a failed list lets the transcript through", "a_save_of_the_list_that_failed", [(
        "\tif k.keep(ctx, k.sources, wholeFile) {\n\t\tk.keep(ctx, k.transcript, length)\n\t}\n",
        "\tk.keep(ctx, k.sources, wholeFile)\n\tk.keep(ctx, k.transcript, length)\n")]),
    ("the transcript is saved to its end", "a_line_and_a_row_that_arrive", [(
        "k.keep(ctx, k.transcript, length)", "k.keep(ctx, k.transcript, max(length, wholeFile))")]),
    ("the pass that stops the list holds the transcript back", "a_list_that_another_writer_moved", [(MOVED, MOVED.replace("return true", "return false"))]),
    ("a stopped list holds the transcript back later", "a_list_that_another_writer_moved", [(FIRST, FIRST.replace("return true", "return !f.stopped"))]),
    ("another name of the list", "TestAClaudeSaveKeepsTheListOfSourcesBeforeTheTranscript", [(
        "const SourcesSuffix = \".envoy-sources.ndjson\"", "const SourcesSuffix = \".envoy-sources.json\"")]),
    ("sessions save one after the other", "TestAClaudeSaveThatWaitsForItsListHoldsNoOtherSession", [
        ("\t\"strings\"\n", "\t\"strings\"\n\t\"sync\"\n"),
        ("func (k *claudeKeeper) save(ctx context.Context) {\n", "var oneSave sync.Mutex\n\nfunc (k *claudeKeeper) save(ctx context.Context) {\n\toneSave.Lock()\n\tdefer oneSave.Unlock()\n")]),
    ("the restore reads the list first", "while_another_pod_saves", [("{k.transcript, k.sources, k.record}", "{k.sources, k.transcript, k.record}")]),
    ("a leftover list beside a saved transcript without a list is trusted", "without_a_saved_one,_on_a_kept_volume", [(
        "if !ok && k.transcript.saved == ompsessions.Absent {", "if !ok {")]),
    ("a list of which nothing was saved is distrusted", "of_a_session_of_which_nothing_was_saved", [(
        "if !ok && k.transcript.saved == ompsessions.Absent {", "if !ok && k.transcript.saved == 0 {")]),
    ("a session without a list counts as one that lost it", "of_a_session_that_never_had_one", [(
        "\tif errors.Is(err, os.ErrNotExist) {\n\t\treturn nil\n\t}\n\tf.lost = true\n\treturn err\n", "\tf.lost = true\n\tif errors.Is(err, os.ErrNotExist) {\n\t\treturn nil\n\t}\n\treturn err\n")]),
    ("an emptied row is forgotten in the next pod", "beside_an_emptied_one,_on_a_new_disk", [("row, row, len(row) == 0", "row, row, false")]),
    ("a removed list is forgotten", "without_a_saved_one,_on_a_kept_volume", [("\tf.lost = true\n\treturn err\n", "\treturn err\n")]),
    ("the restore keeps another list", "beside_another_list_on_a_kept_volume", [("\terr := os.Remove(f.path)\n", "\tvar err error\n")]),
    ("only the end of a long list is known", "longer_than_a_window", [("= int64(len(row)), row, row,", "= int64(len(row)), lastWindow(row), row,")]),
    ("only the end of a long list is known after a lost answer", "longer_than_a_window", [("\t\t\tif !f.list {\n", "\t\t\tif len(row) > tailWindow {\n")]),
    ("a lost list starts again from the disk", "cut_at_the_end_of_a_line,_and_then_continued", [("\t\tf.lost = true\n\t\tk.logf(", "\t\tf.seen = nil\n\t\tk.logf(")]),
    ("a list that lost lines at the end of a line is lost", "cut_at_the_end_of_a_line", [(
        "case !bytes.HasSuffix(list, []byte(\"\\n\")) || !bytes.HasPrefix(f.seen, list):", "default:")]),
    ("a list cut inside a line is no loss", "cut_inside_a_line", [("case !bytes.HasSuffix(list, []byte(\"\\n\")) || !bytes.HasPrefix(f.seen, list):", "case !bytes.HasPrefix(f.seen, list):")]),
    ("a list that cannot be read for a while is lost", "a_fifo_for_a_while", [("\tcase unread:\n", "\tcase unread:\n\t\tf.lost = true\n")]),
    ("a list that cannot be read keeps the old row", "a_fifo_for_a_while", [("if !f.lost && !unread && wholeLines(f.seen) {", "if !f.lost && wholeLines(f.seen) {")]),
    ("a first save without an answer is forgotten", "gone_after_a_first_save_without_an_answer", [(
        "if bytes.Equal(want, f.tail) && len(f.pending) == 0 {", "if bytes.Equal(want, f.tail) {")]),
    ("an emptying save without an answer is forgotten", "readable_again_after_an_emptying_save_without_an_answer", [(
        "if bytes.Equal(want, f.tail) && len(f.pending) == 0 {", "if bytes.Equal(want, f.tail) && (len(want) > 0 || len(f.pending) == 0) {")]),
    ("lines that are no JSON are saved", "with_a_line_that_is_no_JSON", [("if !json.Valid(line) {", "if len(line) == 0 && !json.Valid(line) {")]),
    ("broken UTF-8 is saved", "with_broken_UTF-8", [("if !utf8.Valid(content) || ", "if !utf8.Valid(nil) || ")]),
    ("a line without its newline is saved", "with_a_line_that_lacks_only_its_newline", [("|| !bytes.HasSuffix(content, []byte(\"\\n\")) {", "|| len(content) == 0 {")]),
]
wrong = []


def test(name, *arguments):
    done = subprocess.run(["go", "test", *arguments, "./internal/launcher", "-count=1"], cwd=DAEMON, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace")
    failed = re.findall(r"--- FAIL: (\S+)", done.stdout)
    return done.returncode, failed, done.stdout


def overlay(at, text):
    copy, table = f"{HERE}/{at}.go", f"{HERE}/{at}.json"
    open(copy, "w").write(text)
    json.dump({"Replace": {KEEPER: copy}}, open(table, "w"))
    return "-overlay=" + table


source = open(KEEPER).read()
for name, _, changes in CONTROLS:
    for old, new in changes:
        assert source.count(old) == 1, (name, old, source.count(old))
assert os.environ.get("LEGION_TEST_PG_DSN"), "no PostgreSQL for the tests"

for name, arguments in (("the lists' tests", ["-run", LISTS, "-v"]), ("the whole package", [])):
    code, failed, out = test(name, *arguments)
    print(f"== {name}: exit {code}, {len(re.findall(r'--- PASS', out))} passed by name, failed {failed}")
    print("\n".join("   " + l[:300] for l in (out.splitlines()[-3:] if code == 0 else [l for l in out.splitlines() if re.search(r"FAIL|_test\.go:|error|panic", l)][:40])), flush=True)
    if code:
        wrong.append(name)

code, failed, out = test("before", overlay("before", open(BEFORE).read()), "-run", LISTS)
print(f"== the code before this fix: exit {code}")
print("\n".join("   " + f for f in failed) or "\n".join("   " + l for l in out.splitlines()[-15:]), flush=True)
if not failed:
    wrong.append("the code before this fix")

for at, (name, wanted, changes) in enumerate(CONTROLS):
    text = source
    for old, new in changes:
        text = text.replace(old, new)
    code, failed, out = test(name, overlay(at, text), "-run", LISTS)
    red = any(wanted in f for f in failed)
    print(f"== control, {name}: {'red' if red else 'NOT RED'} in {wanted} ({len(failed)} failed)")
    if not red:
        wrong.append(name)
        print("\n".join("   " + l[:260] for l in (failed or out.splitlines()[-15:])))
    sys.stdout.flush()

print("WRONG: " + "; ".join(wrong) if wrong else f"ALL AS WANTED, {len(CONTROLS)} controls")
sys.exit(bool(wrong))
