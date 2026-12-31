import { expect, test } from "bun:test";
import { chmodSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  captureCommand,
  dispatchApiAnswer,
  dispatchDocInsert,
  ghAnswer,
} from "../../../skills/owner-proxy/scripts/lib/commands.ts";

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

test("dispatch preserves a native status after a warning on stderr", () => {
  const body = "ARTIFACT_NOT_FOUND: document not found";
  expect(dispatchApiAnswer(1, body, "warning: settings changed\ndispatch: status: 404\n")).toEqual({
    status: 404,
    body: { error: body },
  });
  expect(dispatchApiAnswer(137, body, "dispatch: status: 404\n").status).toBe(500);
});

test("dispatch doc-read exposes a deleted document after its stdout warning", () => {
  expect(
    dispatchApiAnswer(
      1,
      "warning: settings changed\nARTIFACT_DELETED: document deleted\n",
      "warning: token expiring\n"
    ).status
  ).toBe(410);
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
  expect(ghAnswer('HTTP/2.0 200 OK\n\n{"state":"open"}', 0)).toEqual({
    status: 200,
    body: { state: "open" },
  });
});

test("a read times out while an acknowledged descendant still holds its output open", async () => {
  const connected = Promise.withResolvers<void>();
  const gate = Bun.listen({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      open() {
        connected.resolve();
      },
      data() {},
    },
  });
  const stalled = Promise.withResolvers<never>();
  const watchdog = setTimeout(
    () => stalled.reject(new Error("capture or descendant did not complete")),
    12_000
  );
  try {
    const bin = join(dir, "git");
    writeFileSync(
      bin,
      `#!/bin/sh
"$1" -e "$2" &
printf 'partial output\\n'
wait
`
    );
    chmodSync(bin, 0o755);
    const holder = `
      const closed = Promise.withResolvers();
      await Bun.connect({
        hostname: "127.0.0.1",
        port: ${gate.port},
        socket: { data() {}, close() { closed.resolve(); } },
      });
      await closed.promise;
    `;
    const capture = captureCommand([bin, process.execPath, holder], { timeoutMs: 3_000 });
    const [result] = await Promise.race([
      Promise.all([capture, connected.promise]),
      stalled.promise,
    ]);
    expect(result).toMatchObject({ code: null, timedOut: true, stdout: "partial output\n" });
  } finally {
    clearTimeout(watchdog);
    gate.stop(true);
  }
}, 15_000);

test("a command that is not installed is a failed read, never a crash", async () => {
  const result = await captureCommand([join(dir, "missing", "git")], { timeoutMs: 5_000 });
  expect(result).toMatchObject({ code: 127, timedOut: false });
  expect(result.stderr).toContain("could not start");
});

function dispatchThat(name: string, out: string, err: string, code: number): string {
  const folder = join(dir, name);
  mkdirSync(folder);
  const bin = join(folder, "dispatch");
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
