# The jq definition that reads Dispatch's access log lines out of a server's stderr, which
# scripts/e2e/dispatch-doc-links.sh puts after the jq definitions of Dispatch's lines
# (packages/dispatch/e2e/acceptance/dispatch-lines.jq) and before its summary program.
# `request_lines` is each line of the text . whose message is `dispatch: request`, as an object of
# its fields, in any form a build writes (line_fields): slog's text line, slog's JSON object or the
# Cloud JSON object of logging.NewCloudHandler, since a run reads the server of its head and of the
# base commit it builds. A text line's values are strings; a JSON line's are as JSON gives them.
def request_lines: split("\n") | map(line_fields | select(.message == "dispatch: request"));
