# lib/dispatch-request-line.ts

`dispatchRequestLine(line)` reads one line of Dispatch's log as the line the server writes for each request it served, whose message is `dispatch: request`, and gives that line's members by name, or nothing for any other line.
The server writes that line as one JSON object, its message the member `message` and its numbers JSON numbers ([Access log](../../../../docs/site/src/content/docs/dispatch/server/access-log.md#access-log)).
A build before that form, which a rollback or a run of an older commit starts, wrote the line in slog's text, its message `msg` and every value text: such a line is read field by field, a quoted value whole, so a field that a quoted user agent seems to hold is none of the line's.
A log that holds both forms reads each line in its own form.
A line that does not parse is read for its JSON members and for its text fields, whatever it begins with, so a request line that lost its front or stands behind another writer's partial line still gives the members that are left; an escaped member inside another value is none of the line's.
A JSON line without its closing `}` can still be being written, so it gives nothing.
The message is matched whole, since the previous-shared-token warning's message starts with the same words.
`requestNumber(value)` reads a member as a whole number in either form: the JSON line's number or the text line's digits.

The live-conversation checks read Dispatch's log with it (`dispatchLogRefusals`, `oldPluginRefusals` and `paneDelivery`), as do [`results-many-heads.ts`](../results-many-heads.md), [`answers-cursor.ts`](../answers-cursor.md), the timing run of [`dispatch-delivery-intents.ts`](../dispatch-delivery-intents.md) and the [`workflow-production` readers](../workflow-production.md).

`lib/dispatch-request-line.test.ts` reads a text line and its JSON twin to the same members, each whole and with its front lost or another writer's words before it, and refuses the previous-shared-token warning in either form, another message's line, another writer's line that quotes a request line, a JSON line cut short and an empty line.

Run the parser regression with `bazel test --config=ci //scripts/e2e/lib:bun_test_dispatch_request_line`.
`//scripts/e2e/lib:bun_test_dispatch_access_consumers` checks the conversation refusal, history-probe allowance and pane-accept readers with both encodings.
