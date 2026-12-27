# released-plugin-late-btw.sh

- `released-plugin-late-btw.sh`

  Asks a side question (BTW) in a comment of a session on the last published `pi-envoy`, `claude-envoy` or `codex-envoy`, whose plugin does not know this checkout's comment rules.
  The listener hands the question on as an ordinary comment and reports that to Dispatch, so the session shows the words once and runs no side question.
  Dispatch's own page then says beside the attempt that the agent cannot answer side questions until its plugin is updated.

Each row starts a NATS server, a listener, a Dispatch server with the built dashboard and one program with the plugin's published files unchanged.
Dispatch runs on a scratch database that has the later release's key-form column and its default (`storetest.OpenRelease1Mapping`).
[`lib/released-plugins.sh`](./lib/released-plugins.md#libreleased-pluginssh) says which releases run and how each one is driven.
The stand-in model answers a side question with an error, and records it, so a question that did run is seen.

```sh
LEGION_TEST_PG_DSN=postgres://postgres:postgres@127.0.0.1:5432/postgres bash scripts/e2e/released-plugin-late-btw.sh
RELEASED_PLUGINS_ONLY=7 LEGION_TEST_PG_DSN=... bash scripts/e2e/released-plugin-late-btw.sh
```

| Row | What happens to the question |
| --- | --- |
| 1 | The program is suspended when the question is stored, and is killed. It starts again before the topic's frame comes. |
| 2 | The session's NATS connection is cut and the row gives the first hand-on back. The connection returns, the question comes again, and then the topic's frame comes. |
| 3 | As row 2, and the listener stops and starts between the two hand-ons. |
| 4 | The session does not follow the topic, and the question comes in time. |
| 4b | The session follows the topic, the question comes in time, and the topic's frame comes behind it. |
| 5 | After row 1, a person sends a Retry in steer, and the session shows it with its text. |
| 6 | After row 4, a person mentions the session in steer in a new comment, and the session shows it. |
| 7 | The session takes the topic's frame first, and then the question comes in time. |

In each row the first attempt must read `sent` with `shown_as_comment`, no error and no reply, and Chromium must show the line on the comment's page once.
The row reads the attempt after the session's consumer has no frame left to acknowledge, since the listener reports before it acknowledges.
Row 1 suspends the program, and does not end it, because a send to a session with no connection reads `queued`, not `sent`.
The rows hold the topic's frame at a proxy between Dispatch and NATS, and row 7 holds the send at a proxy in front of the listener.

## Controls

Each control changes one rule of the listener, as [`released-plugin-once.sh`](./released-plugin-once.md#controls) says.

| Control | What the listener does | Rows that must fail |
| --- | --- | --- |
| `btw-as-asked` | It hands the question on with its mode and the event's id. | 1, 2 and 3 on `claude-envoy` and `codex-envoy`, and 4b on `pi-envoy`: the question does not show |
| `no-report` | It sends no report. | all: the attempt has no line |
| `report-only-a-shown-card` | It reports only a question that no other frame came before. | 7: the attempt has no line |
| `retry-as-the-event` | It hands a Retry on with the event's id. | 5: the Retry does not show |

## What it needs

The script needs what [`released-plugin-once.sh`](./released-plugin-once.md#what-it-needs) needs, and also Python 3, a loopback PostgreSQL server with pgvector and Chromium.
The database login must create and drop databases.
`RELEASED_PLUGINS_CHROMIUM` defaults to `/usr/local/bin/chromium`, and then to Playwright's own.
`RELEASED_PLUGINS_DISPATCH` and `RELEASED_PLUGINS_WEB_DIST` name a Dispatch built with `-tags testhooks` and a built dashboard, and without them the script builds both.
