# The jq definition that reads Dispatch's access log lines out of a server's stderr, which
# scripts/e2e/dispatch-doc-links.sh puts after the jq definitions of Dispatch's lines
# (entry_fields, packages/dispatch/e2e/acceptance/lib.sh) and before its summary program.
# `request_lines` is each line of the text . whose message is `dispatch: request`, as an object of
# its fields, in either form a build writes (entry_fields' line_fields): one JSON object
# (logging.NewCloudHandler), as this tree's server writes it, or slog's text line, as the base
# commit a run builds can write it. A text line's values are strings; a JSON line's are as JSON
# gives them.
def request_lines: split("\n") | map(line_fields | select(.message == "dispatch: request"));
