"""The text edits of the join, in the directory that argv[1] names."""
import sys

ROOT = sys.argv[1]
IDS = sys.argv[2:] == ["ids"]


def swap(path, *pairs):
    with open(f"{ROOT}/{path}", encoding="utf-8") as f:
        text = f.read()
    for old, new in pairs:
        assert text.count(old) == 1, (path, text.count(old), old)
        text = text.replace(old, new)
    with open(f"{ROOT}/{path}", "w", encoding="utf-8") as f:
        f.write(text)


swap("packages/envoy/ARCHITECTURE.md",
     ("  The read of one session then fails as an outage, so a claim of its issue",
      "  The read of one session, or of the session that holds a role, then fails as an outage, so a claim of its issue"))
if IDS:
    sys.exit()
swap("packages/envoy/ARCHITECTURE.md",
     ("  A session that is named but not in the list (`GET /api/v2/agents?ids=`, and the holder of a claim in the command bar's list of agents) then reads `unknown` too, and not `gone`.",
      "  The holder of a claim that the list lacks then reads `unknown` in the command bar's list of agents too, and not `gone`."))
swap("packages/envoy/.changes/unreleased/INFRA-9354-native-absence-Added-20270101-190000.yaml",
     ("  `GET /api/v2/agents?ids=` and the command bar's list of agents then give `unknown`, and not `gone`, for\n"
      "  a session that the list lacks. `on` needs `DISPATCH_SESSION_DELIVERY=envoy`: without it the server,\n"
      "  `config check` and `migrate` stop and name both settings.",
      "  The command bar's list of agents then gives `unknown`, and not `gone`, for the holder of a claim that\n"
      "  the list lacks. In the OpenAPI document of `/api/v2`, the schema of the agents list is now `AgentPage`.\n"
      "  `on` needs `DISPATCH_SESSION_DELIVERY=envoy`: without it the server, `config check` and `migrate` stop\n"
      "  and name both settings."))
