import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  cloudLogFields,
  jsonLogFields,
  logFields,
} from "../../../packages/dispatch/scripts/dispatch-log-line";
import { type DispatchLogLine, dispatchJsonLogLine, dispatchLogLine } from "./dispatch-log-line";

// lib/dispatch-log-line.ts over the stderr of two local starts of Dispatch, each serving a read of
// the results route and of the v2 checks route on the agent token: testdata/dispatch-log/text.stderr
// from a build whose default handler is slog's text handler, as this tree's is, and head.stderr
// from a build that logs through logging.NewCloudHandler, where a signed-in person also read an ask
// and pressed Stop on a turn of a session no one listens for (the `dispatch: agent stop` line,
// cause no_responder). Each file holds the start's lines from its listening line to its last one.
// slog-json.stderr holds text.stderr's two access lines and head.stderr's dev sign-in warning, each
// line's record (its time, level, message and attributes) written through
// slog.NewJSONHandler(os.Stdout, nil).Handle by a throwaway program run with go run.

const captured = (name: "text" | "head" | "slog-json") =>
  readFileSync(join(import.meta.dir, "testdata", "dispatch-log", `${name}.stderr`), "utf8")
    .split("\n")
    .filter((line) => line !== "");
const text = captured("text");
const cloud = captured("head");
const slogJson = captured("slog-json");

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
  test("reads the access line of the text form, of slog's JSON form and of the Cloud form", () => {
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
    expect(reads(slogJson, dispatchLogLine)).toEqual([
      {
        bytes: 47,
        db_calls: 1,
        elapsed_ms: 2,
        route: "/api/v1/issues/{key}/results",
        severity: "INFO",
        status: 404,
      },
      {
        bytes: 53,
        db_calls: 1,
        elapsed_ms: 0,
        route: "/api/v2/issues/{key}/checks",
        severity: "INFO",
        status: 404,
      },
    ]);
    expect(reads(cloud, dispatchLogLine)).toEqual([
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

  test("reads every line of each capture but none of another program's output", () => {
    for (const line of [...text, ...slogJson, ...cloud]) {
      expect(dispatchLogLine(line), line).toBeDefined();
    }
    for (const line of [
      "  ✓  1 [chromium] › e2e/doc-links.e2e.ts › a row",
      "[1]",
      cloud[0]?.slice(0, -1) ?? "",
      slogJson[0]?.slice(0, -1) ?? "",
      "",
    ]) {
      expect(dispatchLogLine(line), line).toBeUndefined();
    }
  });
});

describe("dispatchJsonLogLine, for a reader of this tree's own server", () => {
  test("reads every line of each form as dispatchLogLine reads it", () => {
    for (const line of [...text, ...slogJson, ...cloud]) {
      expect(dispatchJsonLogLine(line), line).toBeDefined();
      expect(dispatchJsonLogLine(line), line).toEqual(dispatchLogLine(line));
    }
  });

  test("reads one line alike in each form, slog's WARN as WARNING", () => {
    const [results, , signIn] = slogJson.map(dispatchJsonLogLine);
    const textResults = dispatchJsonLogLine(
      text.find((line) => line.includes("route=/api/v1/issues/{key}/results")) ?? ""
    );
    // The slog JSON line is the text line's record, so it holds the same fields, each number a
    // JSON number where the text line holds its digits.
    expect(results).toEqual({
      fields: {
        ...textResults?.fields,
        bytes: 47,
        db_calls: 1,
        db_ms: 1,
        db_wait_ms: 0,
        elapsed_ms: 2,
        roster_wait_ms: 0,
        status: 404,
      },
      message: "dispatch: request",
      severity: "INFO",
    });
    expect(textResults?.fields).toMatchObject({ bytes: "47", status: "404" });
    const cloudSignIn = cloud.find((line) => line.includes("dev sign-in"));
    expect(signIn?.severity).toBe("WARNING");
    expect(signIn).toEqual(dispatchJsonLogLine(cloudSignIn ?? ""));
  });

  // dispatch-live-stop.ts's routeStopLines keeps each line of the rig's Dispatch logs whose
  // message this reader reads as `dispatch: agent stop`, and logLines holds each kept line's
  // fields to the press it answers: its severity, its person and session, its turn, its outcome
  // and cause, and its counts and elapsed time as whole numbers.
  test("reads the stop line as dispatch-live-stop's routeStopLines and logLines read it", () => {
    const stops = cloud.filter(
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
// Both copies must take and refuse the same lines. Its cloudLogFields takes the Cloud form alone.
describe("packages/dispatch's copy of the reader", () => {
  const quoted = 'time=2026-12-18T17:51:17Z level=WARN msg="a \\"quoted\\" word" path=/x';
  const nearMisses = [
    '{"time":"2026-12-18T17:51:17Z","message":"dispatch: request"}',
    '{"time":"2026-12-18T17:51:17Z","severity":"INFO"}',
    '{"severity":5,"message":"dispatch: request"}',
    '{"severity":"INFO","message":null}',
    '{"time":"2026-12-18T17:51:17Z","level":"INFO"}',
    '{"level":5,"msg":"dispatch: request"}',
    '{"level":"INFO","msg":null}',
    '{"time":"2026-12-18T17:51:17Z","level":"INFO","message":"dispatch: request"}',
    '{"time":"2026-12-18T17:51:17Z","severity":"INFO","msg":"dispatch: request"}',
    '["INFO","dispatch: request"]',
    '"dispatch: request"',
    cloud[0]?.slice(0, -1) ?? "",
    slogJson[0]?.slice(0, -1) ?? "",
    'time=2026-12-18T17:51:17Z msg="dispatch: request"',
    "time=2026-12-18T17:51:17Z level=INFO",
    "  ✓  1 [chromium] › e2e/doc-links.e2e.ts › a row",
    "",
  ];
  const asFields = (line: DispatchLogLine | undefined) =>
    line === undefined
      ? undefined
      : { ...line.fields, message: line.message, severity: line.severity };

  test("takes the captured lines of every form, and refuses the near misses, as this one does", () => {
    for (const line of [...text, ...slogJson, ...cloud, quoted, ...nearMisses]) {
      expect(logFields(line), line).toEqual(asFields(dispatchLogLine(line)));
      expect(jsonLogFields(line), line).toEqual(asFields(dispatchJsonLogLine(line)));
    }
    expect(jsonLogFields(quoted)).toEqual({
      message: 'a "quoted" word',
      path: "/x",
      severity: "WARNING",
      time: "2026-12-18T17:51:17Z",
    });
    for (const line of nearMisses) expect(jsonLogFields(line), line).toBeUndefined();
  });

  test("cloudLogFields takes the Cloud form alone", () => {
    for (const line of cloud) expect(cloudLogFields(line), line).toEqual(jsonLogFields(line));
    for (const line of [...text, ...slogJson, quoted, ...nearMisses]) {
      expect(cloudLogFields(line), line).toBeUndefined();
    }
  });
});
