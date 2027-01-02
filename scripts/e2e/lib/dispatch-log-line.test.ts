import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  wholeNumber as copyWholeNumber,
  jsonLogFields,
  logFields,
} from "../../../packages/dispatch/scripts/dispatch-log-line";
import {
  type DispatchLogLine,
  dispatchJsonLogLine,
  dispatchLogLine,
  dispatchLogLineRefusal,
  wholeNumber,
} from "./dispatch-log-line";

const captured = (name: "text" | "head" | "slog-json") =>
  readFileSync(join(import.meta.dir, "testdata", "dispatch-log", `${name}.stderr`), "utf8")
    .split("\n")
    .filter((line) => line !== "");
const text = captured("text");
const cloud = captured("head");
const slogJson = captured("slog-json");
const stopText =
  'time=2026-12-18T23:53:28.608Z level=INFO msg="dispatch: agent stop" session_id=01a28b93-2ef8-73a9-9082-581adb5aea0c caller_kind=person person=alice acting_session="" session_plugin="" session_plugin_version="" turn_id=3203f0f4-5cb0-49d3-9789-cf8a86d0f190 outcome=no_answer withdrawn_recorded=0 withdrawn_skipped=0 elapsed_ms=1 cause=no_responder session_plugin_error="registry read failed"';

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

  test("reads one line alike in each form, slog's WARN as WARNING", () => {
    const [results, , signIn] = slogJson.map(dispatchLogLine);
    const textResults = dispatchLogLine(
      text.find((line) => line.includes("route=/api/v1/issues/{key}/results")) ?? ""
    );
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
    expect(signIn).toEqual(dispatchLogLine(cloudSignIn ?? ""));
  });
});

describe("dispatchJsonLogLine, for a reader of this tree's own server", () => {
  test("reads each line of the Cloud form as dispatchLogLine reads it", () => {
    for (const line of cloud) {
      expect(dispatchJsonLogLine(line), line).toBeDefined();
      expect(dispatchJsonLogLine(line), line).toEqual(dispatchLogLine(line));
    }
  });

  test("reads no line of slog's text or of slog's JSON", () => {
    for (const line of [...text, stopText, ...slogJson]) {
      expect(dispatchJsonLogLine(line), line).toBeUndefined();
    }
  });

  test("reads the stop line as dispatch-live-stop's routeStopLines and logLines read it, and dispatchLogLine an older build's", () => {
    const stops = cloud.filter(
      (line) => dispatchJsonLogLine(line)?.message === "dispatch: agent stop"
    );
    expect(stops).toHaveLength(1);
    for (const [line, read] of [
      [stops[0] ?? "", dispatchJsonLogLine],
      [stopText, dispatchLogLine],
    ] as const) {
      const stop = read(line);
      expect(stop?.severity, line).toBe("INFO");
      expect(stop?.fields, line).toMatchObject({
        acting_session: "",
        caller_kind: "person",
        cause: "no_responder",
        outcome: "no_answer",
        person: "alice",
        session_id: "01a28b93-2ef8-73a9-9082-581adb5aea0c",
        turn_id: "3203f0f4-5cb0-49d3-9789-cf8a86d0f190",
      });
      const counts = ["withdrawn_recorded", "withdrawn_skipped", "elapsed_ms"];
      expect(
        counts.map((count) => wholeNumber(stop?.fields[count])),
        line
      ).toEqual([0, 0, 1]);
      expect(stop?.fields.record_error, line).toBeUndefined();
    }
    expect(dispatchLogLine(stopText)?.fields.withdrawn_recorded).toBe("0");
  });
});

describe("packages/dispatch's copy of the reader", () => {
  const quoted =
    'time=2026-12-18T17:51:17Z level=WARN msg="a \\"quoted\\" word msg=other path=/inside" path="/x path=/nested msg=ignored"';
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
    '["trace level=ERROR msg=other"]',
    'go: downloading example.com/m v1.0.0 level=ERROR msg="dispatch: request"',
    'level=INFO time=2026-12-18T17:51:17Z msg="dispatch: request"',
    'time=2026-12-18T17:51:17Z msg="dispatch: request" level=INFO',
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
    expect(logFields(quoted)).toEqual({
      message: 'a "quoted" word msg=other path=/inside',
      path: "/x path=/nested msg=ignored",
      severity: "WARNING",
      time: "2026-12-18T17:51:17Z",
    });
    for (const line of [...text, ...slogJson, quoted]) {
      expect(jsonLogFields(line), line).toBeUndefined();
    }
    for (const line of nearMisses) {
      expect(dispatchLogLine(line), line).toBeUndefined();
      expect(dispatchJsonLogLine(line), line).toBeUndefined();
      expect(logFields(line), line).toBeUndefined();
      expect(jsonLogFields(line), line).toBeUndefined();
    }
  });

  test("wholeNumber reads a JSON line's number and a text line's digits as the copy's does", () => {
    const max = Number.MAX_SAFE_INTEGER;
    const read: [unknown, number | undefined][] = [
      [0, 0],
      ["0", 0],
      [47, 47],
      ["47", 47],
      ["007", 7],
      [max, max],
      [String(max), max],
      [max + 1, undefined],
      [String(max + 2), undefined],
      [-1, undefined],
      ["-1", undefined],
      [1.5, undefined],
      ["1.5", undefined],
      ["", undefined],
      [" 47", undefined],
      [true, undefined],
      [null, undefined],
      [undefined, undefined],
    ];
    for (const [value, number] of read) {
      expect(wholeNumber(value), String(value)).toBe(number);
      expect(copyWholeNumber(value), String(value)).toBe(number);
    }
  });
});

describe("dispatchLogLineRefusal", () => {
  const validRefusals = [
    'time=2026-12-18T23:58:39.834Z level=ERROR msg="dispatch: stream write failed" err="broken pipe"',
    '{"time":"2026-12-18T23:58:39.834Z","level":"ERROR","msg":"dispatch: stream write failed","err":"broken pipe"}',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"ERROR","message":"dispatch: stream write failed","err":"broken pipe"}',
    'time=2026-12-18T23:58:39.834Z level=WARN msg="dispatch: agent disconnected" session=s1',
    'time=2026-12-18T23:58:39.834Z level=WARN msg="dispatch: dropped frame" seq=7',
    'time=2026-12-18T23:58:39.834Z level=WARN msg="dispatch: stream stalled" session=s1',
    '{"time":"2026-12-18T23:58:39.834Z","level":"WARN","msg":"dispatch: agent disconnected","session":"s1"}',
    '{"time":"2026-12-18T23:58:39.834Z","level":"WARN","msg":"dispatch: dropped frame","seq":7}',
    '{"time":"2026-12-18T23:58:39.834Z","level":"WARN","msg":"dispatch: stream stalled","session":"s1"}',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"WARNING","message":"dispatch: agent disconnected","session":"s1"}',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"WARNING","message":"dispatch: dropped frame","seq":7}',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"WARNING","message":"dispatch: stream stalled","session":"s1"}',
    'time=2026-12-18T23:58:39.834Z level=INFO msg="dispatch: request" route=/api/v1/issues status=404',
    'time=2026-12-18T23:58:39.834Z level=INFO msg="dispatch: request" route=/api/v1/issues status=503',
    '{"time":"2026-12-18T23:58:39.834Z","level":"INFO","msg":"dispatch: request","route":"/api/v1/issues","status":404}',
    '{"time":"2026-12-18T23:58:39.834Z","level":"INFO","msg":"dispatch: request","route":"/api/v1/issues","status":503}',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"INFO","message":"dispatch: request","route":"/api/v1/issues","status":409}',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"INFO","message":"dispatch: request","route":"/api/v1/issues","status":500}',
  ];

  const validNonRefusals = [
    'time=2026-12-18T23:58:39.834Z level=INFO msg="dispatch: agent stream opened" frame=1',
    'time=2026-12-18T23:58:39.834Z level=INFO msg="saw level=ERROR status=500"',
    '{"time":"2026-12-18T23:58:39.834Z","level":"INFO","msg":"dispatch: agent stream opened","frame":1}',
    '{"time":"2026-12-18T23:58:39.834Z","level":"INFO","msg":"saw level=ERROR status=500"}',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"INFO","message":"dispatch: agent stream opened","frame":1}',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"INFO","message":"saw \\"severity\\":\\"ERROR\\" \\"status\\":500"}',
    'time=2026-12-18T23:58:39.834Z level=WARN msg="dispatch: dev sign-in minted a session cookie" email=alice',
    '{"time":"2026-12-18T23:58:39.834Z","level":"WARN","msg":"dispatch: dev sign-in minted a session cookie","email":"alice"}',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"WARNING","message":"dispatch: dev sign-in minted a session cookie","email":"alice"}',
    'time=2026-12-18T23:58:39.834Z level=INFO msg="dispatch: request" route=/healthz status=200',
    'time=2026-12-18T23:58:39.834Z level=INFO msg="dispatch: request" route=/auth/_dev/signin status=302',
    '{"time":"2026-12-18T23:58:39.834Z","level":"INFO","msg":"dispatch: request","route":"/healthz","status":200}',
    '{"time":"2026-12-18T23:58:39.834Z","level":"INFO","msg":"dispatch: request","route":"/auth/_dev/signin","status":302}',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"INFO","message":"dispatch: request","route":"/healthz","status":200}',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"INFO","message":"dispatch: request","route":"/auth/_dev/signin","status":302}',
  ];

  const malformedRefusals = [
    'time=2026-12-18T23:58:39.834Z level=ERROR msg="dispatch: stream write failed',
    'time=2026-12-18T23:58:39.834Z level=ERROR msg="dispatch: stream write failed" trace_id=first trace_id=second',
    'time=2026-12-18T23:58:39.834Z level=INFO msg="dispatch: listening" level=ERROR',
    '{"time":"2026-12-18T23:58:39.834Z","level":"ERROR","msg":"dispatch: stream write failed',
    '{"time":"2026-12-18T23:58:39.834Z","level":"ERROR"}',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"ERROR","message":"dispatch: stream write failed',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"ERROR"}',
    'time=2026-12-18T23:58:39.834Z level=WARN msg="dispatch: agent stream dropped',
    'time=2026-12-18T23:58:39.834Z level=WARN msg="dispatch: frame dropped" seq=1 seq=2',
    '{"time":"2026-12-18T23:58:39.834Z","level":"WARN","msg":"dispatch: agent frame dropped',
    '{"time":"2026-12-18T23:58:39.834Z","level":"WARN","stream":"s1"}',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"WARNING","message":"dispatch: stream stalled',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"WARNING","agent":"s1"}',
    'time=2026-12-18T23:58:39.834Z level=INFO msg="dispatch: request" status=502 err="bad gateway',
    'time=2026-12-18T23:58:39.834Z level=INFO msg="dispatch: request" status=404 trace_id=1 trace_id=2',
    '{"time":"2026-12-18T23:58:39.834Z","level":"INFO","msg":"dispatch: request","status":503,"err":"upstream',
    '{"time":"2026-12-18T23:58:39.834Z","level":"INFO","msg":"dispatch: request","status":404',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"INFO","message":"dispatch: request","status":500,"err":"broken',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"INFO","message":"dispatch: request","status":409',
    ':39.834Z","severity":"ERROR","message":"dispatch: stream write failed","err":"broken pipe"}',
    ':39.834Z","severity":"WARNING","message":"dispatch: agent disconnected","session":"s1"}',
    '","message":"dispatch: request","route":"/api/v1/issues","status":503}',
    '  ✓  1 [chromium] › e2e/doc-li{"time":"2026-12-18T23:58:39.834Z","severity":"ERROR","message":"dispatch: stream write failed"}',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"INFO","message":"dispatch: li"severity":"ERROR","message":"dispatch: stream write failed"}',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"INtime=2026-12-18T23:58:39.834Z level=ERROR msg="dispatch: stream write failed"',
    'level=ERROR msg="x{"time":"2026-12-18T23:58:39.834Z","severity":"INFO","message":"dispatch: request","status":200}',
  ];

  const nonLogAndBenignMalformed = [
    "",
    "  ✓  1 [chromium] › e2e/doc-links.e2e.ts › a row",
    "[1]",
    "ERROR: another program failed",
    "WARNING: agent stream closed by another program",
    "HTTP status 500",
    'time=2026-12-18T23:58:39.834Z level=INFO msg="dispatch: listening',
    'time=2026-12-18T23:58:39.834Z level=INFO msg="dispatch: listening" trace_id=1 trace_id=2',
    'time=2026-12-18T23:58:39.834Z level=WARN msg="dispatch: dev sign-in',
    'time=2026-12-18T23:58:39.834Z level=INFO msg="dispatch: request" status=200 err="cut',
    'time=2026-12-18T23:58:39.834Z level=INFO msg="dispatch: request" status=4040 err="cut',
    '{"time":"2026-12-18T23:58:39.834Z","level":"INFO","msg":"dispatch: listening',
    '{"time":"2026-12-18T23:58:39.834Z","level":"WARN","msg":"dispatch: dev sign-in',
    '{"time":"2026-12-18T23:58:39.834Z","level":"INFO","msg":"dispatch: request","status":200',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"INFO","message":"dispatch: listening',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"WARNING","message":"dispatch: dev sign-in',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"INFO","message":"dispatch: request","status":302',
    '{"severity":"INFO","message":"dispatch: request","user_agent":"probe status=500 level=ERROR","status":200',
    '{"time":"2026-12-18T23:58:39.834Z","severity":"INFO","message":"saw \\"severity\\":\\"ERROR\\" \\"status\\":500',
    ':39.834Z","severity":"INFO","message":"dispatch: request","route":"/healthz","status":200}',
    'pane wrote {\\"severity\\":\\"ERROR\\",\\"message\\":\\"dispatch: stream write failed\\",\\"status\\":500}',
  ];

  test("flags valid refusal lines and accepts valid non-refusal lines in all three forms", () => {
    for (const line of validRefusals) {
      expect(dispatchLogLine(line), line).toBeDefined();
      expect(dispatchLogLineRefusal(line), line).toBe(true);
    }
    for (const line of validNonRefusals) {
      expect(dispatchLogLine(line), line).toBeDefined();
      expect(dispatchLogLineRefusal(line), line).toBe(false);
    }
    expect(text.filter(dispatchLogLineRefusal)).toHaveLength(2);
    expect(slogJson.filter(dispatchLogLineRefusal)).toHaveLength(2);
    expect(cloud.filter(dispatchLogLineRefusal)).toHaveLength(4);
  });

  test("flags malformed refusal lines and ignores non-log or benign malformed lines in all three forms", () => {
    for (const line of malformedRefusals) {
      expect(dispatchLogLine(line), line).toBeUndefined();
      expect(dispatchLogLineRefusal(line), line).toBe(true);
    }
    for (const line of nonLogAndBenignMalformed) {
      expect(dispatchLogLine(line), line).toBeUndefined();
      expect(dispatchLogLineRefusal(line), line).toBe(false);
    }
  });
});
