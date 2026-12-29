# lib/dispatch_log_line.py

The reader of the lines a Dispatch server writes to stderr, for this repository's Python programs: `packages/envoy/scripts/card_questions.py` reads a server's log with it.

```python
from dispatch_log_line import line_fields

fields = line_fields(line)  # a stderr line without its newline: its fields, or None
```

It gives a line's fields with its `message` and `severity` among them, as `packages/dispatch/scripts/dispatch-log-line.ts`'s `logFields` does, and takes and refuses the lines that `logFields` takes and refuses.
`line_fields` reads any of three forms: slog's text line (`time=… level=… msg="…" key=value`), slog's JSON object with a string `level` and `msg`, and the JSON object of `logging.NewCloudHandler` with a string `severity` and `message`.
A line of slog's forms has its `msg` as `message` and its `level` as `severity`, with slog's `WARN` named `WARNING`; a text line's values are strings.
A text line with a repeated field name is refused whole, including a repeated `msg`, so a later field cannot disguise another message as the line the reader wants.
The server's default logger writes slog's text, and its writers with handlers of their own write slog's JSON.
`json_line_fields` is the reader of this checkout's own server, and reads every form as `line_fields` does.

The program can read a build other than the head, so the reader takes every form.
A program outside `scripts/e2e` puts this directory on `sys.path` relative to its own file and sets `sys.dont_write_bytecode`, so no `__pycache__` is written beside the module.

`test_dispatch_log_line.py` (`//scripts/e2e/lib:dispatch_log_line_test`) reads the lines captured in `testdata/dispatch-log` (two local starts, and slog JSON lines of their records), and the near misses `dispatch-log-line.test.ts` holds the TypeScript readers to.
