import { expect, jest, test } from "bun:test";
import { chmodSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { readAsDispatchOwner } from "../../../skills/owner-proxy/scripts/kinds/dispatch/transport.ts";
import {
  captureCommand,
  dispatchApiAnswer,
  dispatchDocInsert,
  ghAnswer,
} from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { dispatchVisibleDestination } from "../../../skills/owner-proxy/scripts/lib/dispatch-visible-write.ts";
import {
  JudgeReadHttpAnswer,
  JudgeReadHttpFailure,
} from "../../../skills/owner-proxy/scripts/lib/judge-read-failures.ts";
import { readRecordDocument } from "../../../skills/owner-proxy/scripts/lib/record-doc.ts";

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
test("only the final Markdown inspection POST is classified as read-only", () => {
  const command = (path: string) => ["dispatch", "api", "--path", path, "--method", "POST"];
  expect(dispatchVisibleDestination(command("/api/v2/markdown-round-trips"))).toBeUndefined();
  expect(dispatchVisibleDestination(command("/api/v1/markdown/round-trip"))).toBe(
    "/api/v1/markdown/round-trip"
  );
  expect(dispatchVisibleDestination(command("/api/v2/comments"))).toBe("/api/v2/comments");
});

test("dispatch api uses a native stderr status or treats the failure as an unanswered read", () => {
  expect(dispatchApiAnswer(0, '{"asks":[]}', "")).toEqual({ status: 200, body: { asks: [] } });
  expect(dispatchApiAnswer(1, "", "NOT_FOUND: not found\n").status).toBe(500);
  expect(dispatchApiAnswer(1, "FORBIDDEN: no", "").status).toBe(500);
  expect(dispatchApiAnswer(1, "dispatch: status: 404\n", "").status).toBe(500);
  expect(dispatchApiAnswer(1, "", "connection refused").status).toBe(500);
});

test("dispatch api preserves a missing v2 ask as a 404", () => {
  expect(
    dispatchApiAnswer(1, "ASK_NOT_FOUND: no ask has that id\n", "dispatch: status: 404\n")
  ).toMatchObject({ status: 404, body: { error: "ASK_NOT_FOUND: no ask has that id" } });
});

test("dispatch api preserves refusal of as_of when it prints the HTTP status separately", () => {
  expect(
    dispatchApiAnswer(
      1,
      "QUERY_KEY_UNKNOWN: this route does not declare as_of\n",
      "dispatch: status: 400\n"
    )
  ).toMatchObject({
    status: 400,
    body: { error: "QUERY_KEY_UNKNOWN: this route does not declare as_of" },
  });
});

test("dispatch preserves a native status after a warning on stderr", () => {
  const body = "ARTIFACT_NOT_FOUND: document not found";
  expect(dispatchApiAnswer(1, body, "warning: settings changed\ndispatch: status: 404\n")).toEqual({
    status: 404,
    body: { error: body },
  });
  expect(dispatchApiAnswer(137, body, "dispatch: status: 404\n").status).toBe(500);
});

test("a stale Dispatch status followed by a transport diagnostic is a failed read", () => {
  const stderr = "dispatch: status: 404\nwarning: transport stopped before response\n";
  expect(dispatchApiAnswer(1, "", stderr)).toEqual({
    status: 500,
    body: { error: stderr.trim() },
  });
});

test("an invalid native Dispatch status marker prevents fallback to a legacy error tag", () => {
  const answer = dispatchApiAnswer(1, "NOT_FOUND: not found\n", "dispatch: status: 404 \n");
  expect(answer.status).toBe(500);
});

test("dispatch exposes a deleted document when stderr ends with a native 410", () => {
  expect(
    dispatchApiAnswer(
      1,
      "warning: settings changed\nARTIFACT_DELETED: document deleted\n",
      "warning: token expiring\r\ndispatch: status: 410\r\n"
    ).status
  ).toBe(410);
});

test("a blank line after a native status leaves the Dispatch read unanswered", () => {
  expect(dispatchApiAnswer(1, "NOT_FOUND: not found\n", "dispatch: status: 404\n\n").status).toBe(
    500
  );
});

test.each([
  ["native artifact 404", "ARTIFACT_NOT_FOUND: document not found", "dispatch: status: 404\n", 404],
  ["tag alone", "ARTIFACT_NOT_FOUND: document not found", "", 500],
  ["different native 404", "NOT_FOUND: no route for GET", "dispatch: status: 404\n", 404],
  ["native 410", "ARTIFACT_DELETED: document deleted", "dispatch: status: 410\n", 410],
] as const)("a record document read handles %s", async (_name, stdout, stderr, status) => {
  const result = readRecordDocument(
    async () => dispatchApiAnswer(1, stdout, stderr),
    "REC",
    "owner-proxy-record-2026-12-10-md",
    "owner-proxy-record-2026-12-10.md"
  );
  await expect(result).rejects.toThrow(`answered ${status}`);
});

test("a record document read with a null success body does not establish absence", async () => {
  await expect(
    readRecordDocument(
      async () => dispatchApiAnswer(0, "null", ""),
      "REC",
      "owner-proxy-record-2026-12-10-md",
      "owner-proxy-record-2026-12-10.md"
    )
  ).rejects.toThrow(
    "/api/v2/artifacts?project=REC&issue=none&slug=owner-proxy-record-2026-12-10-md&limit=2 answered an incomplete page"
  );
});

test("dispatch api output that is not JSON is a failure, never a crash", () => {
  expect(dispatchApiAnswer(0, "<html>", "").status).toBe(500);
});

const dir = temporaryDirectory("graph-commands");

test.each([
  {
    name: "final 404",
    stderr: "warning: settings changed\ndispatch: status: 404\n",
    error: undefined,
  },
  {
    name: "stale 404 before a transport warning",
    stderr: "dispatch: status: 404\nwarning: transport stopped before response\n",
    error: "Dispatch owner read failed (exit 1)",
  },
  {
    name: "stdout tag alone",
    stderr: "",
    error: "Dispatch owner read failed (exit 1)",
  },
  {
    name: "final conflict after a stale 404",
    stderr: "dispatch: status: 404\ndispatch: status: 409\n",
    error: "Dispatch answered 409",
  },
  {
    name: "final 410",
    stderr: "warning: settings changed\ndispatch: status: 410\n",
    error: "Dispatch answered 410",
    status: 410,
    errorType: JudgeReadHttpAnswer,
  },
  {
    name: "final 401",
    stderr: "warning: settings changed\ndispatch: status: 401\n",
    error: "Dispatch answered 401",
    status: 401,
    errorType: JudgeReadHttpFailure,
  },
])("scoped Dispatch event read with $name", async ({ name, stderr, error, status, errorType }) => {
  const bin = join(dir, name);
  mkdirSync(bin);
  const route = "/api/v2/events/43?assignee=me&kind=ask&project=TEST";
  writeFileSync(
    join(bin, "agent-secrets"),
    `#!/bin/sh
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
[ "$1" = -- ] || exit 92
shift
[ "$1" = dispatch ] && [ "$2" = api ] && [ "$6" = '${route}' ] || exit 92
printf '%s\\n' 'NOT_FOUND: event not found'
printf '%s' '${stderr}' >&2
exit 1
`,
    { mode: 0o700 }
  );
  const restore = captureEnvironment(["PATH", "DISPATCH_URL"]);
  try {
    process.env.PATH = `${bin}:${process.env.PATH}`;
    process.env.DISPATCH_URL = "http://127.0.0.1:1";
    const config = {
      owner: { email: "fixture@example.test" },
      credentials: { dispatch: "READER", grant_ttl: 60_000 },
    } as ProxyConfig;
    const response = readAsDispatchOwner(config, route);
    if (error === undefined) expect(await response).toBeUndefined();
    else await expect(response).rejects.toThrow(error);
    if (errorType) {
      await expect(response).rejects.toBeInstanceOf(errorType);
      await expect(response).rejects.toMatchObject({ status });
    }
  } finally {
    restore();
  }
});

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
    4_000
  );
  try {
    const bin = join(dir, "git");
    writeFileSync(
      bin,
      `#!/bin/sh
printf 'partial output\\n'
"$1" -e "$2" &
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
    jest.useFakeTimers();
    const capture = captureCommand([bin, process.execPath, holder], { timeoutMs: 3_000 });
    await Promise.race([connected.promise, stalled.promise]);
    jest.advanceTimersByTime(3_000);
    const result = await Promise.race([capture, stalled.promise]);
    expect(result).toMatchObject({ code: null, timedOut: true, stdout: "partial output\n" });
  } finally {
    jest.useRealTimers();
    clearTimeout(watchdog);
    gate.stop(true);
  }
});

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
