# lib/dispatch-live-events.ts

A Dispatch deployment's event feed as a page reads it, for the production check after a deploy.
It opens `/ws/live`, subscribes the event feed and writes one JSON line per frame until an event matches `--until` (exit 0) or `--timeout` seconds pass (exit 1);
Dispatch's refusal of the feed is printed on stderr (exit 1), a usage error exits 2:

```sh
bun scripts/e2e/lib/dispatch-live-events.ts --url https://<dispatch host> \
  --bearer-file <token file> --since <event id> --until '"state":"answered"' --timeout 70
```

`--user <email>` takes the place of `--bearer-file` against a server in header identity (the e2e harness), and `--cookie-file <file>` against one in cookie identity:
the file holds the `Cookie` request header a browser signed in to the deployment sends it, copied from the developer tools' Network panel.
With `--cookie-file` or `--user`, the probe sends `web_build=dev` by default because a signed-in person's live socket requires a nonempty build.
`--web-build <build>` overrides it; an empty value is a usage error.
With `--bearer-file`, the probe sends no build unless `--web-build` is given, because bearer callers are exempt.
`--from-whoami` starts the feed where a page starts its first one (INFRA-292):
it reads `GET /auth/whoami` as that person, prints `{"whoami": {"event_head": <id>, "login": …}}`, waits `--subscribe-after <s>` seconds (`{"subscribing_in": <s>}`) and subscribes from that `event_head`, so a write committed in the wait - after whoami answered, before the socket opened - is replayed to it;
whoami names a person, so it takes `--cookie-file` or `--user` and no `--since`.
The lines are `{"event": …}` for each event, `{"close": <code>, "reason": …}` and `{"resubscribed": <cursor>}` around each reopen - a socket closed at its age (`4001`) or a restart (`1012`) reopens at once, anything else after a backoff - `{"ended": <reason>, "resubscribed":
<cursor>}` where Dispatch drops the feed and leaves the socket open, and `{"duplicate": <id>}` for an event at or below the cursor, which is written once as an event and never again.
The cursor is Dispatch's own `events_start.since` at every subscribe, since Dispatch starts a feed at what it was asked or below it, never above:
a `--since` past its head, and a resume across a reset of its event log, both start lower, and the events after that start are new rather than duplicates.
So an audit that counts the `event` lines counts each event once, however often the feed reopened.
`dispatch-live-events.test.ts` (`bun test scripts/e2e/lib`) runs it against a Bun websocket server that rotates, ends the feed, repeats events, clamps a start and answers whoami a head under a cookie.
The signed-in rows require a build before upgrade and consume events with both the default and an explicit build.
The bearer rows consume an event without a build and retain the timeout case.
