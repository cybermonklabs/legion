# lib/dispatch_log_line.py

The one reader of the lines a Dispatch server writes that this repository's Python programs share: `packages/envoy/scripts/card_questions.py` reads a server's stderr with it, and `scripts/e2e/c-server-production-route-p90.py` reads the entries Cloud Logging stores of production's lines.

```python
from dispatch_log_line import entry_fields, line_fields

fields = line_fields(line)     # a stderr line without its newline: its fields, or None
stored = entry_fields(entry)   # a Cloud Logging entry: its line's fields, or None
```

Each gives a line's fields with its `message` and `severity` among them, as `packages/dispatch/scripts/dispatch-log-line.ts`'s `logFields` does, and takes and refuses the lines that `logFields` takes and refuses.
`line_fields` reads the form this tree's server writes, one JSON object of `logging.NewCloudHandler` with a string `severity` and `message`, and slog's text line of an earlier build (`time=… level=… msg="…" key=value`), with slog's `WARN` named `WARNING` and a text line's values as strings; `json_line_fields` reads the JSON form alone.
`entry_fields` reads an entry's `jsonPayload` with the entry's own `severity`, which Logging moves out of the line, or its `textPayload` as a text line, with that line's own level: Logging stored an earlier build's text lines at their stream's severity, `ERROR`.

Both programs can read a build other than the head, so both take both forms.
A program outside `scripts/e2e` puts this directory on `sys.path` relative to its own file and sets `sys.dont_write_bytecode`, so no `__pycache__` is written beside the module.

`test_dispatch_log_line.py` (`//scripts/e2e/lib:dispatch_log_line_test`) reads the lines of two local starts captured in `testdata/dispatch-log`, the Cloud Logging entries captured in `packages/dispatch/e2e/__tests__/fixtures/dispatch-cloud-lines.json` and `dispatch-text-lines.json`, and the near misses `dispatch-log-line.test.ts` holds the TypeScript readers to.
