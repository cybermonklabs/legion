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
// slog.NewJSONHandler(os.Stdout, nil).Handle by a throwaway program run with go run. The last row
// reads one line of each form through json_line_fields. A host without jq skips the rows by name
// outside CI and fails them under GITHUB_ACTIONS.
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
    'split("\\n") | map(select(. != "") | json_line_fields | {message, severity, entry: (.entry | tostring), address, user_agent, path})'
  );
  const line = {
    address: "127.0.0.1",
    entry: "2",
    message: "dispatch: request authenticated with a previous shared agent token",
    path: "/api/v1/whoami",
    severity: "WARNING",
    user_agent: "curl/8.14.1",
  };
  expect(read).toEqual([line, line, line]);
});
