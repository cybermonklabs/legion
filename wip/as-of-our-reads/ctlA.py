"""Control: the four rows do not answer a past time."""
import subprocess
A = "packages/envoy/internal/dispatch/api/"
M = open("/legion/scratch/tmp/i10462/f/asof/head.txt.main").read().strip()
LINE = 'core.AsOfQuery'


def main(p):
    return subprocess.run(["git", "-C", "/legion/scratch/tmp/i10462/clone1", "show", f"{M}:{p}"], capture_output=True, text=True, check=True).stdout


def query(old=None, new=None):
    def f(t):
        lines = [l for l in t.split("\n") if not l.strip().startswith(LINE)]
        assert len(lines) == len(t.split("\n")) - 1
        t = "\n".join(lines)
        if old:
            assert t.count(old) == 1, old
            t = t.replace(old, new)
        return subprocess.run(["gofmt"], input=t, capture_output=True, text=True, check=True).stdout
    return f


EDIT = {A + p: (lambda q: lambda t: main(q))(A + p) for p in (
    "access/route_api_v2_events+get.go", "issues/route_api_v2_issues_{key}_events+get.go",
    "documents/route_api_v2_artifacts_{id}_events+get.go", "search/route_api_v2_search-results+get.go")}
EDIT[A + "access/v2_logs.go"] = query()
EDIT[A + "search/v2_misc.go"] = query()
EDIT[A + "issues/v2_logs.go"] = query("core.V2Query[issueEventsV2Query](r).OwnerEventsV2Query", "core.V2Query[core.OwnerEventsV2Query](r)")
EDIT[A + "documents/v2_logs.go"] = query("core.V2Query[artifactEventsV2Query](r).OwnerEventsV2Query", "core.V2Query[core.OwnerEventsV2Query](r)")
