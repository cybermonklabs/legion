"""python3 -I repair_guide.py <tree>: the guide for the repair of part 4 (#23279)"""
import sys

path = sys.argv[1] + "/docs/site/src/content/docs/broker/operate.md"
text = open(path, encoding="utf-8").read()
for old, new in (
    (
        """  'timestamp>="'$since'" AND (jsonPayload.sign_in.program="cipher" OR""",
        """  'resource.labels.container_name="<container of the broker>" AND timestamp>="'$since'" AND (jsonPayload.sign_in.program="cipher" OR""",
    ),
    (
        """  'timestamp>="'$since'" AND (jsonPayload.sign_in.program="envoy-login" OR""",
        """  'resource.labels.container_name="<container of envoy-login>" AND timestamp>="'$since'" AND (jsonPayload.sign_in.program="envoy-login" OR""",
    ),
    (
        """- `--paths` has the value of `BROKER_NATS_PATHS_LET_IN`, where that is set.
  Without it the command expects a session on each of the two paths.
""",
        """- `--paths` names the paths on which the stack lets sessions in: `legacy`, `native` or `legacy,native`.
  Without it the command expects a session on each of the two.
  - Where `BROKER_NATIVE_NATS_URLS` is set too, leave it out, whatever `BROKER_NATS_PATHS_LET_IN` says: the servers of that second list always let `native` in.
  - Where `BROKER_NATS_URLS` alone is set and its servers do not have `accountLayout: native`, give the value of `BROKER_NATS_PATHS_LET_IN`, where that is set.
  - Where `BROKER_NATS_URLS` alone is set and its servers have `accountLayout: native`, give `native`.
""",
    ),
    (
        """and where one could not read the hold.
""",
        """and where one could not read the hold or the labels' key.

The broker can store a session's path or list during the sign-in that both judge.
So a `link` or `list` that the broker first had at most five seconds before is excused where `envoy-login` has none yet, or the one that the session had before.
The output says at how many sign-ins that was.
A path or a name of `--expect` counts as compared only after one sign-in at which nothing was excused.

The output also says how many sessions that the broker let in were never compared with a yes of both, and names the first three.
One lost line can do that, so it does not change the exit code.
""",
    ),
    (
        """No difference. Each name that the broker let in, each path and each name of `--expect` was compared at least once with a yes of both, and""",
        """No difference. Each service that the broker let in, each path and each name of `--expect` was compared at least once with a yes of both, and""",
    ),
    (
        """| 2 | A wrong flag, a file that cannot be read, or no time that both logs cover. |""",
        """| 2 | A wrong flag or one with an empty value, a file that cannot be read, a line without its connection or its answer, a count without its program or its numbers, or no time that both logs cover. |""",
    ),
):
    if text.count(old) != 1:
        sys.exit(f"{text.count(old)} times: {old[:90]!r}")
    text = text.replace(old, new)
open(path, "w", encoding="utf-8").write(text)
