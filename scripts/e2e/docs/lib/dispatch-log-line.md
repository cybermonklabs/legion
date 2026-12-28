# lib/dispatch-log-line.ts

The one reader of the lines a Dispatch server writes to stderr, which the drivers under `scripts/e2e` and their libraries share.

```ts
import { dispatchJsonLogLine, dispatchLogLine, wholeNumber } from "./dispatch-log-line";

const stop = dispatchJsonLogLine(line); // { severity, message, fields } or undefined
const older = dispatchLogLine(line);
const elapsed = wholeNumber(stop?.fields.elapsed_ms); // a number, or undefined
```

Each reads a line as its severity, its message and its other fields, in any of three forms: slog's text line (`time=… level=… msg="…" key=value`), slog's JSON object (`time`, `level`, `msg`, then each attribute) and the JSON object of `logging.NewCloudHandler` (`time`, `severity`, `message`, then each attribute).
A line of slog's forms has its `msg` as the message and its `level` as the severity, with slog's `WARN` named `WARNING` as Cloud Logging names it; a text line's values are strings.
A text line with a repeated field name is refused whole, including a repeated `msg`, so a later field cannot disguise another message as the line the reader wants.
The server's default logger writes slog's text, and its writers with handlers of their own write slog's JSON.
`wholeNumber` reads a field that holds a whole number in either kind of value: a JSON line's number or a text line's decimal digits, at most `Number.MAX_SAFE_INTEGER`.

`dispatchJsonLogLine` is the reader of this checkout's own server, and reads every form as `dispatchLogLine` does:
`dispatch-live-stop.ts` reads the stop lines of the three Dispatch processes of its rig, each this checkout's build.
`dispatch-live-stop.sh` copies this file beside the driver into the archived head.
`dispatchLogLine` reads the line of any build, and the other readers here stand on it.
`dispatchLogLineRefusal` says whether a line records a refusal: an error, a warning that names an agent, a frame or a stream, or a request answered 4xx or 5xx.
It also looks for these in a damaged line that `dispatchLogLine` cannot read, and `live-conversation-check.ts` reads each line of the log that is no request line through it.

`dispatch-log-line.test.ts` (`bun test scripts/e2e/lib`) reads the lines captured in `testdata/dispatch-log`: two local starts, one of a build that writes slog's text and one of a build that logs through `logging.NewCloudHandler`, and `slog-json.stderr`, three of their lines' records written through slog's JSON handler.
