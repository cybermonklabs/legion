# lib/dispatch-log-line.ts

The one reader of the lines a Dispatch server writes to stderr, which the drivers under `scripts/e2e` and their libraries share.

```ts
import { dispatchJsonLogLine, dispatchLogLine } from "./dispatch-log-line";

const stop = dispatchJsonLogLine(line); // { severity, message, fields } or undefined
const request = dispatchLogLine(line);
```

Each reads a line as its severity, its message and its other fields.
`dispatchJsonLogLine` reads the form this tree's server writes, one JSON object of `logging.NewCloudHandler` (`time`, `severity`, `message`, then each attribute), and no other line.
`dispatchLogLine` reads that form and slog's text line of an earlier build (`time=… level=… msg="…" key=value`), with slog's `WARN` named `WARNING` as Cloud Logging names it, and a text line's values as strings.

A reader takes both forms where it can read the lines of a build other than the head:
`results-many-heads.ts` reads the access lines of the head and of the baseline build it runs beside it, and `live-conversation-check.ts` reads the lines of the older Dispatch that `--older-dispatch` runs.
A reader of the head's own server reads the JSON form alone:
`dispatch-live-stop.ts` reads the stop lines of the three Dispatch processes of its rig, each this checkout's build.
`dispatch-live-stop.sh` copies this file beside the driver into the archived head.

`dispatch-log-line.test.ts` (`bun test scripts/e2e/lib`) reads the lines of two local starts captured in `testdata/dispatch-log`, one of a text-form build and one of the head's build, and `results-many-heads.test.ts` reads the access lines of both through `accessLinesOf`.
