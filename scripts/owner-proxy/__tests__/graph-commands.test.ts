import { expect, test } from "bun:test";
import { chmodSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  captureCommand,
  dispatchApiAnswer,
  dispatchDocInsert,
  ghAnswer,
} from "../graph/commands.ts";

test("gh api --include gives its status and JSON body, after any line a wrapper printed first", () => {
  expect(
    ghAnswer(
      'a wrapper line\nHTTP/2.0 200 OK\nContent-Type: application/json\n\n{"state":"open"}\n',
      0
    )
  ).toEqual({ status: 200, body: { state: "open" } });
  expect(ghAnswer("HTTP/2.0 404 Not Found\nX: y\n\n{}", 1)).toEqual({ status: 404, body: {} });
});

test("gh output with no status line is a failure, never an empty answer", () => {
  expect(ghAnswer("", 0).status).toBe(500);
});

test("dispatch api answers 200 with its body, and its error code names the status", () => {
  expect(dispatchApiAnswer(0, '{"asks":[]}', "")).toEqual({ status: 200, body: { asks: [] } });
  expect(dispatchApiAnswer(1, "", "NOT_FOUND: not found\n").status).toBe(404);
  expect(dispatchApiAnswer(1, "FORBIDDEN: no", "").status).toBe(403);
  expect(dispatchApiAnswer(1, "", "connection refused").status).toBe(500);
});

test("dispatch api output that is not JSON is a failure, never a crash", () => {
  expect(dispatchApiAnswer(0, "<html>", "").status).toBe(500);
});

const dir = temporaryDirectory("graph-commands");

test("a failed gh command cannot turn its partial HTTP 200 output into a successful read", () => {
  expect(ghAnswer('HTTP/2.0 200 OK\n\n{"state":"open"}', 137).status).toBe(500);
  expect(ghAnswer('HTTP/2.0 200 OK\n\n{"state":"open"}', null).status).toBe(500);
  expect(ghAnswer("HTTP/2.0 404 Not Found\n\n{}", null).status).toBe(500);
  expect(ghAnswer("HTTP/2.0 404 Not Found\n\n{}", 137).status).toBe(500);
});

test("a gh api run that exited non-zero is never a 2xx answer, whatever status line it printed", () => {
  for (const code of [1, 2, 127]) {
    expect(ghAnswer('HTTP/2.0 200 OK\n\n{"state":"open"}', code).status).toBe(500);
    expect(ghAnswer("HTTP/2.0 204 No Content\n\n", code).status).toBe(500);
  }
  // Control: the same output from a run that exited 0 is read as its 2xx answer.
  expect(ghAnswer('HTTP/2.0 200 OK\n\n{"state":"open"}', 0)).toEqual({
    status: 200,
    body: { state: "open" },
  });
});

test("a hanging read command times out even while a descendant holds its pipes open", async () => {
  // The OS pipe must outlive its parent process, so this exercises the real deadline. The
  // descendant holds the pipes for 10 s, well past the 6 s bound, so a reader that waited for
  // them fails; the 3 s deadline leaves a loaded shell time to print its line first.
  const bin = join(dir, "hanging-reader");
  writeFileSync(bin, "#!/bin/sh\nprintf 'partial output\\n'\nsleep 10 &\nwait\n");
  chmodSync(bin, 0o755);
  const started = Date.now();
  const result = await captureCommand([bin], { timeoutMs: 3_000 });
  expect(result).toMatchObject({ code: null, timedOut: true, stdout: "partial output\n" });
  expect(Date.now() - started).toBeLessThan(6_000);
}, 15_000);

test("a command that is not installed is a failed read, never a crash", async () => {
  const result = await captureCommand([join(dir, "no-such-command")], { timeoutMs: 5_000 });
  expect(result).toMatchObject({ code: 127, timedOut: false });
  expect(result.stderr).toContain("could not start");
});

/** A stand-in `dispatch` that prints `out` on stdout and `err` on stderr and exits `code`. */
function dispatchThat(name: string, out: string, err: string, code: number): string {
  const bin = join(dir, name);
  writeFileSync(
    bin,
    `#!/bin/sh\ncat > "${bin}.stdin"\nprintf '%s\\n' "$*" > "${bin}.args"\nprintf '${out}'\nprintf '${err}' >&2\nexit ${code}\n`
  );
  chmodSync(bin, 0o755);
  return bin;
}

const EDIT = {
  project: "REC",
  slug: "owner-proxy-record-2026-12-10-md",
  after: "block:b4",
  markdown: "**graph_items** `x`",
  token: "sha256:ab",
};

test("a refused doc-edit answers its stdout with its stderr, so a refusal behind a warning still reads", async () => {
  const bin = dispatchThat(
    "doc-edit-full",
    "CAP_EXCEEDED: document too large to store\\n",
    "warning: client is old\\n",
    1
  );
  const r = await dispatchDocInsert(EDIT, 5_000, bin);
  expect(r.ok).toBe(false);
  expect(r.text.split("\n")).toContain("CAP_EXCEEDED: document too large to store");
  expect(r.text).toContain("warning: client is old");
});

test("doc-edit sends the insert on stdin with the document token as its precondition", async () => {
  const bin = dispatchThat("doc-edit-ok", "edited\\n", "", 0);
  expect(await dispatchDocInsert(EDIT, 5_000, bin)).toEqual({ ok: true, text: "edited\n" });
  expect(JSON.parse(readFileSync(`${bin}.stdin`, "utf8"))).toEqual([
    { op: "insert", after: "block:b4", markdown: "**graph_items** `x`" },
  ]);
  const args = readFileSync(`${bin}.args`, "utf8");
  expect(args).toContain(
    "doc-edit --project REC --artifact owner-proxy-record-2026-12-10-md --ops-json-file -"
  );
  expect(args).toContain('--precondition-json {"document":"sha256:ab"}');
});
