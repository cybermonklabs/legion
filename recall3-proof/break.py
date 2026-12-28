"""break.py NAME FILE: takes one part of the change away from the staged check, so that a new case has to fail."""
import sys

name, path = sys.argv[1:]
text = open(path).read()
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
    "mean-only": [("\t\t\tif !met {\n\t\t\t\tbelow = 1", "\t\t\tif mean < 0.99 && !met {\n\t\t\t\tbelow = 1")],
    # Only a statement of one project has a time.
    "one-project-times": [("\t\tcase []string:\n\t\t\tprojects = read\n", "")],
    # A statement's time counts once for each of its slices.
    "time-per-slice": [("\t\t\t\t\t\tif !slice.SharedStatement {\n", "\t\t\t\t\t\tif true {\n")],
}[name]
for old, new in changes:
    assert text.count(old) == 1, (name, text.count(old))
    text = text.replace(old, new)
open(path, "w").write(text)
