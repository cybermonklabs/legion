import { expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { accessLinesOf } from "../results-many-heads";

// results-many-heads.ts's accessLinesOf, the read of the server's log that each cell's `access`
// list, its cell.json, its notes (`access: status=… elapsed_ms=… db_calls=… bytes=…`) and the
// summary's access rows are made of. The drive runs the head and a baseline build, and a build
// writes its log in either form: testdata/dispatch-log/text.stderr holds a local start of a build
// whose handler is slog's text handler, as the head's is, and head.stderr one of a build whose
// handler is logging.NewCloudHandler, each serving a read of the results route and of the v2
// checks route on the agent token among the server's other lines (head.stderr also another
// route's access lines).

const logs = temporaryDirectories("results-many-heads");
const captured = (name: "text" | "head") =>
  readFileSync(join(import.meta.dir, "testdata", "dispatch-log", `${name}.stderr`), "utf8");
const lineOf = (log: string, route: string) =>
  log.split("\n").find((line) => line.includes("dispatch: request") && line.includes(route));

for (const [form, want] of [
  [
    "text",
    [
      { bytes: 47, db_calls: 1, elapsed_ms: 2, status: 404 },
      { bytes: 53, db_calls: 1, elapsed_ms: 0, status: 404 },
    ],
  ],
  [
    "head",
    [
      { bytes: 47, db_calls: 1, elapsed_ms: 1, status: 404 },
      { bytes: 53, db_calls: 1, elapsed_ms: 1, status: 404 },
    ],
  ],
] as const) {
  test(`reads the access line of each results and checks read in the ${form} server's log`, () => {
    const log = join(logs(), "dispatch.log");
    const text = captured(form);
    writeFileSync(log, text);
    expect(accessLinesOf(log, 0)).toEqual([
      { ...want[0], line: lineOf(text, "/api/v1/issues/{key}/results") ?? "" },
      { ...want[1], line: lineOf(text, "/api/v2/issues/{key}/checks") ?? "" },
    ]);
  });
}

test("reads from the byte the cell's reads began at, and nothing of a log that is missing", () => {
  const log = join(logs(), "dispatch.log");
  const text = captured("head");
  writeFileSync(log, text);
  const checks = lineOf(text, "/api/v2/issues/{key}/checks") ?? "";
  const from = Buffer.byteLength(text.slice(0, text.indexOf(checks)));
  expect(accessLinesOf(log, from).map(({ line }) => line)).toEqual([checks]);
  expect(accessLinesOf(join(logs(), "absent.log"), 0)).toEqual([]);
});
