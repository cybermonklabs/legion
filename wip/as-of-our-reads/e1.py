"""The reads at a past time in eight parts, the row of a renamed test, and when the ETag of an issue's events covers the cut."""
import re
import subprocess
T = "packages/envoy/internal/dispatch/api/tests/"
NAME = "TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen"
STALE = "TestV2EventPagesAnswerACutAsTheIssueRoute"


def edit(*pairs, fmt=True):
    def f(t):
        for old, new in pairs:
            assert t.count(old) == 1, (t.count(old), old[:90])
            t = t.replace(old, new)
        return subprocess.run(["gofmt"], input=t, capture_output=True, text=True, check=True).stdout if fmt else t
    return f


def without(row):
    def f(t):
        kept = [line for line in t.splitlines(True) if row not in line]
        assert len(kept) == t.count("\n") - 1, len(kept)
        return "".join(kept)
    return f


def one(part):
    return (f"func {NAME}{part}(t *testing.T) {{\n\tt.Parallel()\n"
            "\tif !testserver.InAProcessWhoseGateKeeps(t, 5*time.Minute, graphstore.KindComment) {\n\t\treturn\n\t}\n"
            f"\tEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, composedWithMadeUpCases(), {part - 1})\n}}\n\n")


def inventory(t):
    start, end = t.index(f"func {NAME}1("), t.index("// TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends reads")
    t = t[:start] + "".join(one(part) for part in range(1, 9)) + t[end:]
    return edit((f"// {NAME}1 and the three after it read each row of\n// the as_of harness at a composed route, a fourth of the rows each\n",
                 f"// {NAME}1 and the seven after it read each row of\n// the as_of harness at a composed route, an eighth of the rows each\n"))(t)


WHO, REST = "For callers who are not limited members, the ETag covers ", "For a limited member the server recomputes"
NOW = [(WHO + "the issue's event ", "For callers from whom nothing is hidden, the ETag covers the issue's event "),
       (WHO + "the cut and", "For callers from whom nothing is hidden, the ETag covers the cut and"),
       (REST, "For every other caller the server recomputes")]
EDIT = {
    "packages/envoy/internal/dispatch/api/core/own_subject_events.go": edit(
        ("s.projectEventPage(ctx, page, viewer, viewer,", "s.projectEventPage(ctx, s.Deps.Store.Pool, page, viewer, viewer,")),
    "bazel/test-case-exceptions.tsv": without(f'["{STALE}"]\t300'),
    T + "parts.bzl": edit(('"answers_at_a_cut_%d" % part for part in range(1, 5)', '"answers_at_a_cut_%d" % part for part in range(1, 9)'), fmt=False),
    T + "routes/as_of_equality_test.go": edit(
        ("const equalityGroups = 4\n", "const equalityGroups = 8\n"),
        (f"// {NAME}1 and the three after it are the check\n// t-routes, each on every fourth route:",
         f"// {NAME}1 and the seven after it are the check\n// t-routes, each on every eighth route:"),
        ("// Two of the four tests have no search row,", "// Some of the eight tests have no search row,")),
    T + "routes/export_test.go": edit((f"// {NAME}1 and the three after it.\n", f"// {NAME}1 and the seven after it.\n")),
    T + "routes/route_inventory_test.go": inventory,
    "packages/envoy/internal/dispatch/api/issues/route_api_v2_issues_{key}_events+get.go": edit(*NOW),
    "packages/contracts/schemas/dispatch-openapi-v2/paths/%2Fapi%2Fv2%2Fissues%2F%7Bkey%7D%2Fevents.json": edit(*NOW, fmt=False),
} | {T + f"routes/test_membership/answers_at_a_cut_{part}/{NAME}{part}": (lambda t: "") for part in range(5, 9)}
