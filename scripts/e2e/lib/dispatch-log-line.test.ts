import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { jsonLogFields, logFields } from "../../../packages/dispatch/scripts/dispatch-log-line";
import { type DispatchLogLine, dispatchJsonLogLine, dispatchLogLine } from "./dispatch-log-line";

// lib/dispatch-log-line.ts over the stderr of two local starts of Dispatch, each serving a read of
// the results route and of the v2 checks route on the agent token: testdata/dispatch-log/text.stderr
// from a build whose handler is slog's text handler, and head.stderr from the head's build, which
// writes logging.NewCloudHandler's JSON, where a signed-in person also read an ask and pressed
// Stop on a turn of a session no one listens for (the `dispatch: agent stop` line, cause
// no_responder). Each file holds the start's lines from its listening line to its last one.

const captured = (name: "text" | "head") =>
  readFileSync(join(import.meta.dir, "testdata", "dispatch-log", `${name}.stderr`), "utf8")
    .split("\n")
    .filter((line) => line !== "");
const text = captured("text");
const head = captured("head");

/** What a reader of an access line reads of each results or checks read in `lines`. */
function reads(lines: readonly string[], read: typeof dispatchLogLine) {
  return lines.flatMap((line) => {
    const parsed = read(line);
    if (parsed?.message !== "dispatch: request") return [];
    const { route, status, elapsed_ms, db_calls, bytes } = parsed.fields;
    return /\/(results|checks)$/.test(String(route))
      ? [{ bytes, db_calls, elapsed_ms, route, severity: parsed.severity, status }]
      : [];
  });
}

describe("dispatchLogLine, for a reader of another build's lines too", () => {
  test("reads the access line of the text form and of the JSON form", () => {
    expect(reads(text, dispatchLogLine)).toEqual([
      {
        bytes: "47",
        db_calls: "1",
        elapsed_ms: "2",
        route: "/api/v1/issues/{key}/results",
        severity: "INFO",
        status: "404",
      },
      {
        bytes: "53",
        db_calls: "1",
        elapsed_ms: "0",
        route: "/api/v2/issues/{key}/checks",
        severity: "INFO",
        status: "404",
      },
    ]);
    expect(reads(head, dispatchLogLine)).toEqual([
      {
        bytes: 47,
        db_calls: 1,
        elapsed_ms: 1,
        route: "/api/v1/issues/{key}/results",
        severity: "INFO",
        status: 404,
      },
      {
        bytes: 53,
        db_calls: 1,
        elapsed_ms: 1,
        route: "/api/v2/issues/{key}/checks",
        severity: "INFO",
        status: 404,
      },
    ]);
  });

  test("reads every line of both starts but none of another program's output", () => {
    for (const line of [...text, ...head]) expect(dispatchLogLine(line), line).toBeDefined();
    for (const line of [
      "  ✓  1 [chromium] › e2e/doc-links.e2e.ts › a row",
      "[1]",
      head[0]?.slice(0, -1) ?? "",
      "",
    ]) {
      expect(dispatchLogLine(line), line).toBeUndefined();
    }
  });
});

describe("dispatchJsonLogLine, for a reader of the head's own server", () => {
  test("reads the head's lines and passes over every line of the text form", () => {
    for (const line of head) expect(dispatchJsonLogLine(line), line).toBeDefined();
    for (const line of text) expect(dispatchJsonLogLine(line), line).toBeUndefined();
    expect(reads(head, dispatchJsonLogLine)).toEqual(reads(head, dispatchLogLine));
  });

  // dispatch-live-stop.ts's routeStopLines keeps each line of the rig's Dispatch logs whose
  // message this reader reads as `dispatch: agent stop`, and logLines holds each kept line's
  // fields to the press it answers: its severity, its person and session, its turn, its outcome
  // and cause, and its counts and elapsed time as whole numbers.
  test("reads the head's stop line as dispatch-live-stop's routeStopLines and logLines read it", () => {
    const stops = head.filter(
      (line) => dispatchJsonLogLine(line)?.message === "dispatch: agent stop"
    );
    expect(stops).toHaveLength(1);
    const stop = dispatchJsonLogLine(stops[0] ?? "");
    expect(stop?.severity).toBe("INFO");
    expect(stop?.fields).toMatchObject({
      acting_session: "",
      caller_kind: "person",
      cause: "no_responder",
      outcome: "no_answer",
      person: "alice",
      session_id: "01a28b93-2ef8-73a9-9082-581adb5aea0c",
      turn_id: "3203f0f4-5cb0-49d3-9789-cf8a86d0f190",
      withdrawn_recorded: 0,
      withdrawn_skipped: 0,
    });
    for (const count of ["withdrawn_recorded", "withdrawn_skipped", "elapsed_ms"]) {
      expect(Number.isInteger(stop?.fields[count]), count).toBe(true);
    }
    expect(stop?.fields.record_error).toBeUndefined();
  });
});

// packages/dispatch/scripts/dispatch-log-line.ts holds a copy of this reader for that package's
// programs, with one difference of shape: its fields hold the severity and the message among them.
// Both copies must take and refuse the same lines.
describe("packages/dispatch's copy of the reader", () => {
  const nearMisses = [
    '{"time":"2026-12-18T17:51:17Z","message":"dispatch: request"}',
    '{"time":"2026-12-18T17:51:17Z","severity":"INFO"}',
    '{"severity":5,"message":"dispatch: request"}',
    '{"severity":"INFO","message":null}',
    '{"time":"2026-12-18T17:51:17Z","level":"INFO","msg":"dispatch: request"}',
    '["INFO","dispatch: request"]',
    '"dispatch: request"',
    head[0]?.slice(0, -1) ?? "",
    'time=2026-12-18T17:51:17Z msg="dispatch: request"',
    "time=2026-12-18T17:51:17Z level=INFO",
    'time=2026-12-18T17:51:17Z level=WARN msg="a \\"quoted\\" word" path=/x',
    "  ✓  1 [chromium] › e2e/doc-links.e2e.ts › a row",
    "",
  ];
  const asFields = (line: DispatchLogLine | undefined) =>
    line === undefined
      ? undefined
      : { ...line.fields, message: line.message, severity: line.severity };

  test("takes the captured lines of both forms, and refuses the near misses, as this one does", () => {
    for (const line of [...text, ...head, ...nearMisses]) {
      expect(logFields(line), line).toEqual(asFields(dispatchLogLine(line)));
      expect(jsonLogFields(line), line).toEqual(asFields(dispatchJsonLogLine(line)));
    }
    for (const line of nearMisses.slice(0, 7)) expect(jsonLogFields(line), line).toBeUndefined();
  });
});
