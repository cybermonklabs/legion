import { expect } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

// lib/dispatch-request-lines.jq's request_lines, which dispatch-doc-links.sh reads its server's
// access lines through, after the jq definitions of Dispatch's lines
// (packages/dispatch/e2e/acceptance/dispatch-lines.jq), as that script takes them, over lines
// captured from two local starts of one Dispatch tree: built as it is (slog's text, as this tree's
// server writes) and with logging.NewCloudHandler (the Cloud form); `slog` is the text start's two
// lines, each line's record (its time, level, message and attributes) written through
// slog.NewJSONHandler(os.Stdout, nil).Handle by a throwaway program run with go run. The last rows
// read one line of each form through json_line_fields, JSON objects of neither JSON form through
// line_fields, and the entry Logging stores of each form through fields. A host without jq skips
// the rows by name outside CI and fails them under GITHUB_ACTIONS.
const host = hostGate({ programs: ["jq"] });

const lines = join(
  import.meta.dir,
  "..",
  "..",
  "..",
  "packages/dispatch/e2e/acceptance/dispatch-lines.jq"
);
const logs = temporaryDirectories("dispatch-request-lines");

/** The definitions of Dispatch's lines as dispatch-doc-links.sh takes them, then the file's own. */
function definitions(): string {
  return (
    readFileSync(lines, "utf8") +
    readFileSync(join(import.meta.dir, "dispatch-request-lines.jq"), "utf8")
  );
}

const captured = {
  text: [
    'time=2026-12-18T17:50:21.603Z level=INFO msg="dispatch: request" method=GET route=/api/v1/whoami path=/api/v1/whoami caller_kind=shared-token caller="" host=127.0.0.1:17431 address=127.0.0.1 peer=127.0.0.1 user_agent=curl/8.14.1 status=200 elapsed_ms=0 bytes=123 db_ms=0 db_calls=0 db_wait_ms=0 roster_wait_ms=0',
    'time=2026-12-18T17:50:21.814Z level=WARN msg="dispatch: request authenticated with a previous shared agent token" entry=2 address=127.0.0.1 user_agent=curl/8.14.1 path=/api/v1/whoami',
  ],
  slog: [
    '{"time":"2026-12-18T17:50:21.603Z","level":"INFO","msg":"dispatch: request","method":"GET","route":"/api/v1/whoami","path":"/api/v1/whoami","caller_kind":"shared-token","caller":"","host":"127.0.0.1:17431","address":"127.0.0.1","peer":"127.0.0.1","user_agent":"curl/8.14.1","status":200,"elapsed_ms":0,"bytes":123,"db_ms":0,"db_calls":0,"db_wait_ms":0,"roster_wait_ms":0}',
    '{"time":"2026-12-18T17:50:21.814Z","level":"WARN","msg":"dispatch: request authenticated with a previous shared agent token","entry":2,"address":"127.0.0.1","user_agent":"curl/8.14.1","path":"/api/v1/whoami"}',
  ],
  json: [
    '{"time":"2026-12-18T17:51:17.115755588Z","severity":"INFO","message":"dispatch: request","method":"GET","route":"/api/v1/whoami","path":"/api/v1/whoami","caller_kind":"shared-token","caller":"","host":"127.0.0.1:17432","address":"127.0.0.1","peer":"127.0.0.1","user_agent":"curl/8.14.1","status":200,"elapsed_ms":0,"bytes":123,"db_ms":0,"db_calls":0,"db_wait_ms":0,"roster_wait_ms":0}',
    '{"time":"2026-12-18T17:51:17.16066457Z","severity":"WARNING","message":"dispatch: request authenticated with a previous shared agent token","entry":2,"address":"127.0.0.1","user_agent":"curl/8.14.1","path":"/api/v1/whoami"}',
  ],
};

/** The fields every reader gives `captured`'s second line of each form, slog's WARN as WARNING. */
const warning = {
  address: "127.0.0.1",
  entry: "2",
  message: "dispatch: request authenticated with a previous shared agent token",
  path: "/api/v1/whoami",
  severity: "WARNING",
  user_agent: "curl/8.14.1",
};
const warningFields = "{message, severity, entry: (.entry | tostring), address, user_agent, path}";

/** What the jq `program` gives each line of `stderr`, after the definitions, as JSON. */
function jq(stderr: string, program: string): unknown {
  const log = join(logs(), "run.stderr");
  writeFileSync(log, stderr);
  const run = Bun.spawnSync(
    ["jq", "-c", "-n", "--rawfile", "stderr", log, `${definitions()}$stderr | ${program}`],
    { stderr: "pipe", stdout: "pipe" }
  );
  expect(run.stderr.toString()).toBe("");
  return JSON.parse(run.stdout.toString());
}

host.test("request_lines reads the access line of each form", () => {
  const stderr = [
    "  ✓  1 [chromium] › e2e/doc-links.e2e.ts › a row",
    ...captured.text,
    ...captured.slog,
    ...captured.json,
    '{"time":"2026-12-18T17:51:17.2Z","severity":"INFO","message":"dispatch: request"',
    "",
  ].join("\n");
  expect(jq(stderr, "request_lines | map({message, method, user_agent, status})")).toEqual([
    { message: "dispatch: request", method: "GET", status: "200", user_agent: "curl/8.14.1" },
    { message: "dispatch: request", method: "GET", status: 200, user_agent: "curl/8.14.1" },
    { message: "dispatch: request", method: "GET", status: 200, user_agent: "curl/8.14.1" },
  ]);
});

host.test("request_lines reads no line of another message in any form", () => {
  const stderr = [captured.text[1], captured.slog[1], captured.json[1], "[1]"].join("\n");
  expect(jq(stderr, "request_lines | map({message, method, user_agent, status})")).toEqual([]);
});

host.test("json_line_fields reads one line alike in each form, slog's WARN as WARNING", () => {
  const read = jq(
    [captured.text[1], captured.slog[1], captured.json[1], ""].join("\n"),
    `split("\\n") | map(select(. != "") | json_line_fields | ${warningFields})`
  );
  expect(read).toEqual([warning, warning, warning]);
});

host.test(
  "line_fields reads no JSON object of neither form: one with no level or no msg among them",
  () => {
    const nearMisses = [
      '{"level":"ERROR","event_id":4207}',
      '{"msg":"dispatch: listening"}',
      '{"time":"2026-12-18T17:51:17Z","message":"dispatch: request"}',
      '{"time":"2026-12-18T17:51:17Z","severity":"INFO"}',
      '{"severity":5,"message":"dispatch: request"}',
      '{"severity":"INFO","message":null}',
      '{"level":5,"msg":"dispatch: request"}',
      '{"level":"INFO","msg":null}',
      '{"time":"2026-12-18T17:51:17Z","level":"INFO","message":"dispatch: request"}',
      '{"time":"2026-12-18T17:51:17Z","severity":"INFO","msg":"dispatch: request"}',
    ];
    expect(jq(nearMisses.join("\n"), 'split("\\n") | map(line_fields)')).toEqual([]);
  }
);

// Go's dispatchlog.TextLine takes a text line only where it opens with time=, level= and msg=, so
// another program's line that holds a key=value is no line of the server's.
const textNearMisses = [
  '["trace level=ERROR msg=other"]',
  'go: downloading example.com/m v1.0.0 level=ERROR msg="dispatch: request"',
  'level=INFO time=2026-12-18T17:51:17Z msg="dispatch: request"',
  'time=2026-12-18T17:51:17Z msg="dispatch: request" level=INFO',
];

host.test("line_fields and fields read no text line that does not open as slog's does", () => {
  expect(jq(textNearMisses.join("\n"), 'split("\\n") | map(line_fields)')).toEqual([]);
  const entries = textNearMisses.map((textPayload) => ({ severity: "ERROR", textPayload }));
  expect(jq(JSON.stringify(entries), "fromjson | map(fields)")).toEqual([]);
});

const fieldNearMisses = [
  'time=2026-12-18T17:51:17Z level=INFO msg="dispatch: listening"x addr=127.0.0.1:1',
  'time=2026-12-18T17:51:17Z level=INFO msg="dispatch: listening" addr="127.0.0.1:1"x',
  'time=2026-12-18T17:51:17Z level=WARN msg="a \\"quoted\\""x path=/x',
  'time=2026-12-18T17:51:17Z level=INFO msg="dispatch: listening addr=127.0.0.1:1',
  'time=2026-12-18T17:51:17Z level=INFO msg=other addr=127.0.0.1:1 msg="dispatch: listening"',
  'time=2026-12-18T17:51:17Z level=INFO msg="dispatch: listening" time=other',
  'time=2026-12-18T17:51:17Z level=INFO msg="dispatch: listening" level=ERROR',
  'time=2026-12-18T17:51:17Z level=INFO msg="dispatch: listening" trace_id=first trace_id=second',
  'time=2026-12-18T17:51:17Z level=INFO msg="dispatch: listening" trace_id="" trace_id=""',
  'time=2026-12-18T17:51:17Z level=INFO msg="dispatch: listening" __proto__=first __proto__=second',
];
const quoted =
  'time=2026-12-18T17:51:17Z level=WARN msg="a \\"quoted\\" word msg=other path=/inside" path="/x path=/nested msg=ignored"';

host.test("line_fields and fields read no text line with a field slog does not write", () => {
  expect(jq(fieldNearMisses.join("\n"), 'split("\\n") | map(line_fields)')).toEqual([]);
  const entries = fieldNearMisses.map((textPayload) => ({ severity: "ERROR", textPayload }));
  expect(jq(JSON.stringify(entries), "fromjson | map(fields)")).toEqual([]);
  expect(jq(quoted, "line_fields | {message, severity, path}")).toEqual({
    message: 'a "quoted" word msg=other path=/inside',
    path: "/x path=/nested msg=ignored",
    severity: "WARNING",
  });
});

// Logging stores a JSON line as its entry's jsonPayload, a Cloud line with its severity moved onto
// the entry, and a text line as its textPayload. The text and slog entries here are at ERROR, as
// Logging stores a text line, so a read of the entry's severity in place of the line's own level
// tells; the Cloud payload has no level, so it reads its entry's.
host.test("fields reads the entry of each stored form by its message and its line's level", () => {
  const { severity, ...cloudPayload } = JSON.parse(captured.json[1]);
  const entries = [
    { severity: "ERROR", textPayload: captured.text[1] },
    { severity: "ERROR", jsonPayload: JSON.parse(captured.slog[1]) },
    { jsonPayload: cloudPayload, severity },
  ];
  expect(jq(JSON.stringify(entries), `fromjson | map(fields | ${warningFields})`)).toEqual([
    warning,
    warning,
    warning,
  ]);
});
