# The jq definitions that read Dispatch's access log lines out of a server's stderr, which
# scripts/e2e/dispatch-doc-links.sh puts before its summary program. `request_lines` is each line of
# the text . whose message is `dispatch: request`, as an object of its fields, in either form a
# build writes: one JSON object (logging.NewCloudHandler), as this tree's server writes it, or
# slog's text line, as the base commit a run builds can write it, whose key=value fields
# `slog_fields` reads, a quoted value read back as the string it quotes. A text line's values are
# strings; a JSON line's are as JSON gives them.
def slog_fields:
  [match("([A-Za-z_][A-Za-z0-9_.]*)=(\"(?:[^\"\\\\]|\\\\.)*\"|[^ ]*)"; "g") | .captures | map(.string)]
  | map({key: .[0], value: (.[1] | if startswith("\"") then (try fromjson catch .) else . end)})
  | from_entries;
def request_lines:
  split("\n")
  | map(
      (if startswith("{") then fromjson? | objects
       else select(contains("msg=\"dispatch: request\"")) | slog_fields | .message = .msg end)
      | select(.message == "dispatch: request")
    );
