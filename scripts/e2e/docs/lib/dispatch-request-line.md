# lib/dispatch-request-line.ts

`dispatchRequestLine(line)` reads one line of Dispatch's log as the line the server writes for each request it served, whose message is `dispatch: request`, and gives that line's members by name, or nothing for any other line.
The server writes that line as one JSON object, its message the member `message` and its numbers JSON numbers ([Access log](../../../../docs/site/src/content/docs/dispatch/server/access-log.md#access-log)).
A build before that form, which a rollback or a run of an older commit starts, wrote the line in slog's text, its message `msg` and every value text: such a line is read field by field, a quoted value whole, so a field that a quoted user agent seems to hold is none of the line's.
A log that holds both forms reads each line in its own form.
A line that does not parse is read for its JSON members and for its text fields, whatever it begins with, so a request line that lost its front or stands behind another writer's partial line still gives the members that are left; an escaped member inside another value is none of the line's.
A JSON line without its closing `}` can still be being written, so it gives nothing.
What stands in front of such a request is not in its answer, so a reader that judges the line, and does not only count its request, takes `wholeRequestLine(line)`: it gives a request only for a JSON line that parses or for slog's text fields, and leaves every other line to `dispatchLogLineRefusal` ([`dispatch-log-line.ts`](dispatch-log-line.md)) or to the reader's own refusal.
The message is matched whole, since the previous-shared-token warning's message starts with the same words.
[`dispatch-log-line.ts`](dispatch-log-line.md) reads the members and fields, and its `wholeNumber(value)` reads a member as a whole number in either form.

The live-conversation check `paneDelivery` counts requests with `dispatchRequestLine`, as do [`results-many-heads.ts`](../results-many-heads.md), [`answers-cursor.ts`](../answers-cursor.md) and the timing run of [`dispatch-delivery-intents.ts`](../dispatch-delivery-intents.md).
The live-conversation checks `dispatchLogRefusals` and `oldPluginRefusals` and the [`workflow-production` readers](../workflow-production.md) judge a line with `wholeRequestLine`.

`lib/dispatch-request-line.test.ts` reads a text line and its JSON twin to the same members, each whole and with its front lost or another writer's words before it, which `wholeRequestLine` gives for no damaged JSON line, and refuses the previous-shared-token warning in either form, another message's line, another writer's line that quotes a request line, a JSON line cut short and an empty line.

Run the parser regression with `bazel test --config=ci //scripts/e2e/lib:bun_test_dispatch_request_line`.
`//scripts/e2e/lib:bun_test_dispatch_access_consumers` checks the conversation refusal, history-probe allowance and pane-accept readers with both encodings.
