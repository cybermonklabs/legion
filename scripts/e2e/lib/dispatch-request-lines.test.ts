import { expect } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

// lib/dispatch-request-lines.jq's request_lines, which dispatch-doc-links.sh reads its server's
// access lines through, after the jq definitions of Dispatch's lines it takes from
// packages/dispatch/e2e/acceptance/lib.sh (entry_fields), as that script takes them, over lines
// captured from two local starts of one Dispatch tree: built as it is (the slog text a base
// commit's server writes) and with logging.NewCloudHandler (the JSON this tree's server writes).
// A host without bash or jq skips the row by name outside CI and fails it under GITHUB_ACTIONS.
const host = hostGate({ programs: ["bash", "jq"] });

const lib = join(import.meta.dir, "..", "..", "..", "packages/dispatch/e2e/acceptance/lib.sh");
const logs = temporaryDirectories("dispatch-request-lines");

/** entry_fields as dispatch-doc-links.sh takes it, then the file's own definition. */
function definitions(): string {
  const read = Bun.spawnSync(["bash", "-c", '. "$1" && printf %s "$entry_fields"', "lib", lib], {
    stderr: "pipe",
    stdout: "pipe",
  });
  expect({ code: read.exitCode, stderr: read.stderr.toString() }).toEqual({ code: 0, stderr: "" });
  return (
    read.stdout.toString() + readFileSync(join(import.meta.dir, "dispatch-request-lines.jq"), "utf8")
  );
}

const captured = {
  text: [
    'time=2026-12-18T17:50:21.603Z level=INFO msg="dispatch: request" method=GET route=/api/v1/whoami path=/api/v1/whoami caller_kind=shared-token caller="" host=127.0.0.1:17431 address=127.0.0.1 peer=127.0.0.1 user_agent=curl/8.14.1 status=200 elapsed_ms=0 bytes=123 db_ms=0 db_calls=0 db_wait_ms=0 roster_wait_ms=0',
    'time=2026-12-18T17:50:21.814Z level=WARN msg="dispatch: request authenticated with a previous shared agent token" entry=2 address=127.0.0.1 user_agent=curl/8.14.1 path=/api/v1/whoami',
  ],
  json: [
    '{"time":"2026-12-18T17:51:17.115755588Z","severity":"INFO","message":"dispatch: request","method":"GET","route":"/api/v1/whoami","path":"/api/v1/whoami","caller_kind":"shared-token","caller":"","host":"127.0.0.1:17432","address":"127.0.0.1","peer":"127.0.0.1","user_agent":"curl/8.14.1","status":200,"elapsed_ms":0,"bytes":123,"db_ms":0,"db_calls":0,"db_wait_ms":0,"roster_wait_ms":0}',
    '{"time":"2026-12-18T17:51:17.16066457Z","severity":"WARNING","message":"dispatch: request authenticated with a previous shared agent token","entry":2,"address":"127.0.0.1","user_agent":"curl/8.14.1","path":"/api/v1/whoami"}',
  ],
};

/** What request_lines reads of `stderr`, each line's message, method, user agent and status. */
function requestLines(stderr: string): unknown {
  const log = join(logs(), "run.stderr");
  writeFileSync(log, stderr);
  const run = Bun.spawnSync(
    [
      "jq",
      "-c",
      "-n",
      "--rawfile",
      "stderr",
      log,
      `${definitions()}$stderr | request_lines | map({message, method, user_agent, status})`,
    ],
    { stderr: "pipe", stdout: "pipe" }
  );
  expect(run.stderr.toString()).toBe("");
  return JSON.parse(run.stdout.toString());
}

host.test("request_lines reads the access line of the text form and of the JSON form", () => {
  const stderr = [
    "  ✓  1 [chromium] › e2e/doc-links.e2e.ts › a row",
    ...captured.text,
    ...captured.json,
    '{"time":"2026-12-18T17:51:17.2Z","severity":"INFO","message":"dispatch: request"',
    "",
  ].join("\n");
  expect(requestLines(stderr)).toEqual([
    { message: "dispatch: request", method: "GET", status: "200", user_agent: "curl/8.14.1" },
    { message: "dispatch: request", method: "GET", status: 200, user_agent: "curl/8.14.1" },
  ]);
});

host.test("request_lines reads no line of another message in either form", () => {
  expect(requestLines([captured.text[1], captured.json[1], "[1]"].join("\n"))).toEqual([]);
});
