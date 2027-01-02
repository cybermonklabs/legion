"""The join of INFRA-10462/as-of-our-reads with today's group: both sides' parameters of the event page, both lists of routes, and the search description merged by its sentences."""
import os
import re
import subprocess
import tempfile

R = "/legion/scratch/tmp/i10462/"
CLONE = R + "clone1"
OURS_SHA = "9cce4a1793d18c87aaa2101b6481b72218a64bcc"
BASE_SHA = "a81f3478b34d4d3633df8fcad93d7294aec41c52"
CORE = "packages/envoy/internal/dispatch/api/core/"
SEARCH_JSON = "packages/contracts/schemas/dispatch-openapi-v2/paths/%2Fapi%2Fv2%2Fsearch-results.json"
HUNK = re.compile(r"<<<<<<< [0-9a-f]{40}\n(.*?)=======\n(.*?)>>>>>>> [0-9a-f]{40}\n", re.S)


def hunks(*want):
    """Each conflict of a text, in order, by a function of (ours, theirs)."""
    def f(t, m):
        left = list(want)
        t = HUNK.sub(lambda h: left.pop(0)(h[1], h[2]), t)
        assert not left, left
        return t
    return f


def both(a, b):
    return a + b


def theirs_with(*pairs):
    def f(a, b):
        for old, new in pairs:
            assert b.count(old) == 1, (b.count(old), old)
            b = b.replace(old, new)
        return b
    return f


def ours_for(old, new):
    def f(a, b):
        assert a.count(old) == 1, a
        return a.replace(old, new)
    return f


def show(sha, path):
    return subprocess.run(["git", "-C", CLONE, "show", f"{sha}:{path}"], capture_output=True, text=True, check=True).stdout


def by_sentence(t, m):
    d = tempfile.mkdtemp(dir="/tmp", prefix="sent.")
    names = []
    for name, text in (("o", show(OURS_SHA, SEARCH_JSON)), ("b", show(BASE_SHA, SEARCH_JSON)), ("m", m)):
        names.append(f"{d}/{name}")
        with open(names[-1], "w") as out:
            out.write(text.replace(". ", ".\x01\n"))
    r = subprocess.run(["git", "merge-file", "-p", *names], capture_output=True, text=True)
    for n in names:
        os.remove(n)
    os.rmdir(d)
    if r.returncode:
        print(r.stdout[:200])
        print(re.findall(r"<<<<<<<.*?>>>>>>>[^\n]*", r.stdout, re.S))
        raise SystemExit("the description does not merge by its sentences")
    return r.stdout.replace(".\x01\n", ". ")


def checks_then_events(a, b):
    return b + "  ],\n" + a


SOLVE = {
    "packages/envoy/cmd/dispatch/route_declarations_test.go": hunks(both),
    CORE + "event_names.go": hunks(
        ours_for("viewer model.Viewer, cuts []EventCut) error", "viewer model.Viewer, cuts []EventCut, seesEveryProject func() bool) error"),
        lambda a, b: ""),
    CORE + "event_visibility.go": hunks(
        ours_for("viewer, planViewer model.Viewer) error", "viewer, planViewer model.Viewer, seesEveryProject func() bool) error"),
        theirs_with(("s.cutEventPayloads(ctx, viewer,", "s.cutEventPayloads(ctx, q, viewer,"),
                    ("s.projectRecordedPlans(ctx, page.plans,", "projectRecordedPlans(ctx, q, page.plans,"))),
    CORE + "events.go": hunks(
        ours_for("viewer, *planViewer)", "viewer, *planViewer, seesUnknownReplySource(ctx, reads.rows, viewer))")),
    "packages/envoy/internal/dispatch/api/search/v2_misc.go": hunks(
        ours_for("Without it a search also runs", "Without it a search, but for the q of one key alone described above, also runs")),
    SEARCH_JSON: by_sentence,
    CORE + "own_subject_events.go": lambda t, m: theirs_with(("s.projectEventPage(ctx, page, viewer, viewer,", "s.projectEventPage(ctx, s.Deps.Store.Pool, page, viewer, viewer,"))("", t),
    "packages/envoy/internal/dispatch/asof/testdata/absent-fields.json": hunks(lambda a, b: b + a, checks_then_events),
}
