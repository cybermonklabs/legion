"""break.py NAME FILE: takes one part of the change away from the staged check, so that a new case has to fail. break.py FILE lists the names that fit it:
the server of the dry run reads one project in a statement, so its set has no shared statement to break."""
import sys

changes = {
    # A walk's row counts by its distance alone.
    "distance-only": [("if id := row.Project + \"\\x00\" + row.ID; ids[id] {", "if id := row.Project + \"\\x00\" + row.ID; len(exact.Rows) > 0 && row.Distance <= exact.Rows[len(exact.Rows)-1].Distance {")],
    # The recall is the share of what the walk returned.
    "divide-by-walk": [("k := min(len(exact.Rows), 100)", "k := min(len(exact.Rows), len(run.Rows))")],
    # The reference is cut at 100 rows, as in version 2.
    "keep-no-ties": [("if at >= limit && row.Distance > rows[limit-1].Distance {", "if at >= limit {"), ("for len(rows) > limit && rows[len(rows)-1].Distance > rows[limit-1].Distance {", "for len(rows) > limit {")],
    # A form's references exist before its read ended.
    "partly-read": [("\tconn, err := m.snapshotConn(ctx)\n\tif err != nil {\n\t\treturn err\n\t}\n\tdefer func() { _ = conn.Close(context.Background()) }()\n\tfor _, statement := range []string{\n\t\tmrStatementTimeout(ctx),",
                     "\tevery.Exact, one.Exact = make([]mrRun, len(queries)), make([]mrRun, len(queries))\n\tconn, err := m.snapshotConn(ctx)\n\tif err != nil {\n\t\treturn err\n\t}\n\tdefer func() { _ = conn.Close(context.Background()) }()\n\tfor _, statement := range []string{\n\t\tmrStatementTimeout(ctx),")],
    # One query under 0.94 is not seen.
    "mean-only": [("\t\t\tif !met {\n\t\t\t\tbelow = \"1\"", "\t\t\tif mean < 0.99 && !met {\n\t\t\t\tbelow = \"1\"")],
    # Only a statement of one project has a time.
    "one-project-times": [("\t\tcase []string:\n\t\t\tprojects = read\n", "")],
    # A statement's time counts once for each of its slices.
    "time-per-slice": [("\t\t\t\t\t\tif !slice.SharedStatement {\n", "\t\t\t\t\t\tif true {\n")],
    # The limits are compared with no allowance for rounding.
    "no-rounding": [("mean >= 0.99-rounding && low >= 0.94-rounding", "mean >= 0.99 && low >= 0.94")],
    # A value at its limit is below the floor.
    "limits-excluded": [("mean >= 0.99-rounding && low >= 0.94-rounding", "mean > 0.99+rounding && low > 0.94+rounding")],
    # The allowance hides a missed row.
    "wide-rounding": [("const rounding = 1e-9", "const rounding = 1e-3")],
    # A reference that was cut short is scored.
    "cut-short-scored": [("len(f.Exact[i].Rows) < 100 {\n\t\t\treturn true", "len(f.Exact[i].Rows) < 100 {\n\t\t\treturn false")],
    # The form is invalid, but a stop prints its score.
    "cut-short-printed": [("\t\tcase f.cutShort():\n\t\t\tbelow = \"\"\n", "")],
    # A walk with fewer rows than the reference makes its form invalid.
    "short-walk-refused": [("\t\tif !f.Exact[i].Found {\n\t\t\tf.Verdict", "\t\tif !f.Exact[i].Found || !run.marked() && len(run.Rows) < k {\n\t\t\tf.Verdict")],
    # A row that the exact read did not find makes no form invalid.
    "unfound-row-allowed": [("\t\tif !f.Exact[i].Found {\n\t\t\tf.Verdict, f.Reason = \"invalid\", \"run_not_found_again\"\n\t\t}\n", "")],
    # A failed search is a miss of 0.
    "failed-search-scored": [("\t\tif run.Error != \"\" {\n\t\t\tf.Verdict, f.Reason = \"invalid\", \"search_failed\"\n\t\t}\n", "")],
    # The reason of a failed search gives way to its graph's.
    "failed-search-renamed": [("\t\tif run.Error != \"\" {\n\t\t\tf.Verdict", "\t\tif run.Error != \"\" && run.PlansOK {\n\t\t\tf.Verdict")],
    # The K line prints the score of a reference that was cut short.
    "cut-short-on-k": [("f.Judged, queriesWalked, f.scores(f.Mean, f.Low),", "f.Judged, queriesWalked, fmt.Sprintf(\"%.4f|%.2f\", f.Mean, f.Low),")],
    # The A line does.
    "cut-short-on-a": [("len(markedValues), f.scores(mMean, mLow), markedCount,", "len(markedValues), fmt.Sprintf(\"%.4f|%.2f\", mMean, mLow), markedCount,")],
    # An answer with the filter_budget mark is not looked at.
    "cut-short-judged-only": [("if len(run.Rows) == 100 && len(f.Exact[i].Rows) < 100 {", "if !run.marked() && len(run.Rows) == 100 && len(f.Exact[i].Rows) < 100 {")],
    # A slice that has fewer than 100 rows is refused too.
    "short-slice-refused": [("if len(run.Rows) == 100 && len(f.Exact[i].Rows) < 100 {", "if len(run.Rows) <= 100 && len(f.Exact[i].Rows) < 100 {")],
    # The exact read of a slice with no graph has no time.
    "no-graph-untimed": [("\t\t\t\t\tcase \"read_exactly_missing\":\n\t\t\t\t\t\texactMS += ms\n\t\t\t\t\t\tmaxExactMS = max(maxExactMS, ms)\n", "")],
}
text = open(sys.argv[-1]).read()
if len(sys.argv) == 2:
    sys.exit(print(*(name for name, parts in changes.items() if "SharedStatement" in text or name not in ("one-project-times", "time-per-slice"))))
name, path = sys.argv[1:]
for old, new in changes[name]:
    assert text.count(old) == 1, (name, text.count(old))
    text = text.replace(old, new)
open(path, "w").write(text)
