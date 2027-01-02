"""usage: rows.py <operate.md> -- puts the two settings for programs into the table of envoy-login's own settings"""
import sys
p = sys.argv[1]; s = open(p).read()
i = s.index("### Programs that sign in at `envoy-login`\n"); head = s.index("| Setting | Holds | Required |\n", i); rows = s.index("| `ENVOY_LOGIN_PROGRAM_GOOGLE_PROJECTS` |", head); end = s.index("\n\n", rows) + 2
google, agents = s[rows:end].strip().split("\n")
def two(row, ending):
    assert row.endswith(ending), row[-80:]
    return row[:-len(ending)]
google = two(google, " | only for programs that follow topics |") + " Only for [programs that follow topics](#programs-that-sign-in-at-envoy-login) |\n"
agents = two(agents, " | with the one above |") + " Goes with the one above |\n"
s = s[:head] + s[end:]
before = "Without the two settings below it lets none in."
assert s.count(before) == 1
s = s.replace(before, "Without `ENVOY_LOGIN_PROGRAM_GOOGLE_PROJECTS` and `ENVOY_LOGIN_PROGRAM_AGENT_ACCOUNTS` it lets none in.")
last = "| `ENVOY_LOGIN_METRICS_LISTEN_ADDR` |"; assert s.count(last) == 1
at = s.index("\n", s.index(last)) + 1
s = s[:at] + google + agents + s[at:]
open(p, "w").write(s)
