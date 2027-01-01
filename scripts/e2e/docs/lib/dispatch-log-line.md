# lib/dispatch-log-line.ts

The reader of the lines a Dispatch server writes to stderr, which the drivers under `scripts/e2e` and their libraries share.

```ts
import { dispatchJsonLogLine, dispatchLogLine, wholeNumber } from "./dispatch-log-line";

const stop = dispatchJsonLogLine(line); // { severity, message, fields } or undefined
const older = dispatchLogLine(line);
const elapsed = wholeNumber(stop?.fields.elapsed_ms); // a number, or undefined
```

Each reads a line as its severity, its message and its other fields.
This checkout's server writes one form, the JSON object of `logging.NewCloudHandler` (`time`, `severity`, `message`, then each attribute), and `dispatchJsonLogLine` reads that form alone.
`dispatchLogLine` also reads the forms of an older build: slog's text line (`time=… level=… msg="…" key=value`) and slog's JSON object (`time`, `level`, `msg`, then each attribute).
A line of slog's forms has its `msg` as the message and its `level` as the severity, with slog's `WARN` named `WARNING` as Cloud Logging names it; a text line's values are strings.
A text line with a repeated field name is refused whole, including a repeated `msg`, so a later field cannot disguise another message as the line the reader wants.
`wholeNumber` reads a field that holds a whole number in either kind of value: a JSON line's number or a text line's decimal digits, at most `Number.MAX_SAFE_INTEGER`.

`dispatch-live-stop.ts` reads the stop lines of the three Dispatch processes of its rig, each this checkout's build, through `dispatchJsonLogLine`.
`dispatch-live-stop.sh` copies this file beside the driver into the archived head.
`dispatchLogLine` reads the line of any build.
`textFields` gives the fields of a slog text line in their order, and `damagedJsonMembers` the members left in a JSON line that lost its front or its end; [`dispatch-request-line.ts`](dispatch-request-line.md) reads its requests through both.
`dispatchLogLineRefusal` says whether a line records a refusal: an error, a warning that names an agent, a frame or a stream, or a request answered 4xx or 5xx.
It also looks for these in a damaged line that `dispatchLogLine` cannot read, as JSON members and as text fields whatever the line begins with, so it reports a line that lost its front or stands behind another writer's partial line; an escaped member inside another value is none of the line's, and neither is a text field inside a whole JSON string.
`live-conversation-check.ts` reads each line of the log that is no whole request line through it, so an error in front of a request in the JSON form is reported whatever the request's status.
That does not hold for a request in slog's text form, which an older build writes.

`dispatch-log-line.test.ts` (`bun test scripts/e2e/lib`) reads the lines captured in `testdata/dispatch-log`: two local starts, one of a build that writes slog's text and one of a build that logs through `logging.NewCloudHandler`, and `slog-json.stderr`, three of their lines' records written through slog's JSON handler.
