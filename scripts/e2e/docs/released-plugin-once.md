# released-plugin-once.sh

- `released-plugin-once.sh`

  Runs the last published `pi-envoy`, `claude-envoy` and `codex-envoy` in their own programs against two listeners of this checkout, and counts how often each shows a comment that mentions its session.
  The listeners hand a session on such a plugin each frame of one event under the event's own id and key, so its own duplicate check keeps the second frame out.

Each row starts a NATS server, a listener, an edge listener that serves one project, and one program with the plugin's published files unchanged.
The programs are Oh My Pi, Claude Code and Codex, and [`lib/released-plugins.sh`](./lib/released-plugins.md#libreleased-pluginssh) says which releases and how each one is driven.
A stand-in answers for the model, and a second one for the secrets broker, which the edge listener needs.
Dispatch does not run.
The row builds each frame with this checkout's builders: `outbox.Envelope` for the topic, and `model.CommentDeliveryFrame` for a send, which Dispatch's listener client then sends to the first listener.

```sh
bash scripts/e2e/released-plugin-once.sh
RELEASED_PLUGINS_ONLY=2/claude-envoy bash scripts/e2e/released-plugin-once.sh
```

| Row | What the session does | What it shows |
| --- | --- | --- |
| 1 | It follows the issue's topic and takes the comment in steer. The row holds back its answer, kills it, stores the topic's frame and starts it again. | the comment, once |
| 2 | It takes steer at the edge listener and ends. The topic's frame comes, and it starts again with the first listener. | the comment, once |
| 3 | It holds a role that the comment mentions. The steer goes back unread, a second session claims the role and gets the steer, and the first session's own copy comes. | the comment, once |
| 6 | As row 2, and then a person's Retry in aside. | the comment, and the Retry |
| 7 | It follows the topic, and it also gets the claimant's own copy. The comment mentions nobody. | the comment, once |
| 8 | As row 2, with an edit of the comment behind the topic's frame. | the comment, and then the edit, each once |

In rows 1, 2, 6 and 8 a later comment on the topic must show before the row counts, so a session that lost the topic fails.
In rows 3 and 7 a message from another session has that part.
In row 3 the row itself answers `nak` on the session's subject while the program's own NATS connection is cut, since no released plugin gives a frame back on request.

## Controls

Each control changes one rule of the listener's hand-on, and the script passes when each row that it names fails with the words of its assertion.
The patches are in `scripts/e2e/controls/released-plugins/`, and [Control patches](./control-patches.md) names the tests that keep them applying.

```sh
bash scripts/e2e/released-plugin-once.sh --control as-stored
```

| Control | What the listener does | Rows that must fail |
| --- | --- | --- |
| `as-stored` | It hands each frame on as the stream holds it. | 1, 2: the comment shows twice |
| `as-stored-at-the-edge` | The edge listener alone does so. | 2: the comment shows twice |
| `retry-as-the-event` | It hands a Retry on with the event's id. | 6: the Retry does not show |
| `topic-under-its-own-id` | It gives the topic's frame an id and a key of its own. | 7: the comment shows twice |
| `edit-as-the-creation` | It hands the edit's frame on with the id and key of the comment's creation. | 8: the edit does not show |

## What it needs

The script needs Linux, Go, the repository's Bun, `curl`, `jq`, `openssl`, `patch` and `tar`, and it reads npm's public registry.
It needs no database, container or credential.
A log of each row, and the versions and hashes of all programs, are in the evidence directory.
