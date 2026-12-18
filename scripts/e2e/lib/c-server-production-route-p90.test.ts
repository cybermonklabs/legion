import { expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { isAbsolute, join } from "node:path";
import { requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { shellQuote } from "./script-functions";

// c-server-production-route-p90.py, the production check's read of Dispatch's request log, run as
// the real script under python3 with a stand-in gcloud first on PATH. For each route's query the
// stand-in prints, as `gcloud logging read --format=json` does, the entries Logging makes of the
// lines the row gives that route, picked by the route's terms at the end of the query, and writes
// each argument vector it was given, so a row reads what the script printed, its exit status and
// what it asked gcloud for. No row reads a real log.

const script = join(import.meta.dir, "..", "c-server-production-route-p90.py");
const scratch = temporaryDirectories("route-p90-test");
const project = "example-logging-project";
const start = "2026-12-01T00:00:00Z";
const end = "2026-12-02T00:00:00Z";

/** The script's six routes, in its order: label, method, route, and whether the cohort is the web app's. */
const routes = [
  ["open an ask", "GET", "/api/v1/asks/{id}", true],
  ["answer an ask", "POST", "/api/v1/asks/{id}/answer", true],
  ["read comments", "GET", "/api/v1/issues/{key}/comments", true],
  ["post a comment", "POST", "/api/v1/issues/{key}/comments", true],
  ["Send", "POST", "/api/v1/agents/{session_id}/messages", true],
  ["open an ask, all callers", "GET", "/api/v1/asks/{id}", false],
] as const;

// The line formats a reading keeps for a route whose lines carry every key, so a reading compares
// with earlier readings; a row builds its expected lines from these, never from the script.
const windowFormat = "window %s to %s (end exclusive)";
const pendingFormat = "%-26s %-11s %s %s: n=%d, fewer than 20: pending";
const routeFormat =
  "%-26s %-11s %s %s: n=%d p50=%d p90=%d p99=%d | db_ms p90=%d db_wait_ms p90=%d db_calls p90=%d | over 100 ms: %d";

/** printf's %s, %d and %-<width>s, which the formats above use. */
function printf(format: string, ...values: readonly (string | number)[]): string {
  let next = 0;
  return format.replace(/%(-?)(\d*)[sd]/g, (_, left: string, width: string) => {
    const value = String(values[next++]);
    return left === "-" ? value.padEnd(Number(width)) : value.padStart(Number(width));
  });
}

/** The label, cohort, method and route that open the line of routes[index]. */
function fields(index: number): readonly [string, string, string, string] {
  const [label, method, route, web] = routes[index];
  return [label, web ? "web app" : "all callers", method, route];
}

/** The line of routes[index] up to its colon. */
function head(index: number): string {
  return printf("%-26s %-11s %s %s:", ...fields(index));
}

/** The two forms of an access line: `text`, slog's text line, which a build before the JSON line
 *  wrote and a rollback writes again, and `json`, the JSON object the server writes now
 *  (logging.NewCloudHandler). */
type Encoding = "text" | "json";

/** A request-log line of routes[index] that carries only the keys given, in `encoding`, text unless
 *  given. */
function entry(
  index: number,
  keys: Record<string, number | string>,
  encoding: Encoding = "text"
): string {
  const [, method, route, web] = routes[index];
  if (encoding === "json") {
    return JSON.stringify({
      severity: "INFO",
      message: "dispatch: request",
      method,
      route,
      status: 200,
      ...keys,
      ...(web ? { web_build: "test" } : {}),
    });
  }
  const words = ['msg="dispatch: request"', `method=${method}`, `route=${route}`, "status=200"];
  for (const [key, value] of Object.entries(keys)) words.push(`${key}=${value}`);
  if (web) words.push("web_build=test");
  return words.join(" ");
}

/** The entry Logging makes of `line`, a line the server wrote: a JSON object is a structured entry,
 *  its severity the entry's own and every other member its jsonPayload's, and any other line an
 *  entry whose textPayload is the line. */
function logged(line: string): Record<string, unknown> {
  if (!line.startsWith("{")) return { textPayload: line };
  const { severity, ...jsonPayload } = JSON.parse(line) as Record<string, unknown>;
  return { severity, jsonPayload };
}

/** The term of the script's filter for an access line whose `member` is `value`, in either form. */
function term(member: string, value: string): string {
  return `(textPayload:" ${member}=${value} " OR jsonPayload.${member}="${value}")`;
}

/** The term of the script's filter for a line of the web app's, one that carries web_build. */
const webTerm = ' AND (textPayload:" web_build=" OR jsonPayload.web_build:*)';

/** The terms that end the query of routes[index]. */
function routeTerms(index: number): string {
  const [, method, route, web] = routes[index];
  return `${term("method", method)} AND ${term("route", route)}${web ? webTerm : ""}`;
}

/** Every key the script reads. */
const every = { elapsed_ms: 50, db_ms: 1, db_wait_ms: 0, db_calls: 1 };

// The interpreter python3 reports as sys.executable, resolved once with the caller's environment
// and run directly, as held-port.test.ts runs it: the first python3 on PATH can be a version
// manager's shim, which runs the script with a PATH of its own, without the stand-in gcloud. Without
// python3 a row fails naming it (requireHostTools).
let resolvedPython: string | undefined;
function python(): string {
  if (resolvedPython !== undefined) return resolvedPython;
  requireHostTools("python3");
  const resolved = Bun.spawnSync(["python3", "-I", "-c", "import sys; print(sys.executable)"]);
  const path = resolved.stdout.toString().trim();
  if (resolved.exitCode !== 0 || !isAbsolute(path)) {
    throw new Error(
      `could not resolve the python3 interpreter (exit ${resolved.exitCode}): ${resolved.stderr.toString() || "no absolute executable path"}`
    );
  }
  resolvedPython = path;
  return path;
}

/** What the stand-in gcloud does for one route's query: print these entries, or fail with this error. */
type Read = readonly string[] | { readonly error: string };

/**
 * Runs the script with `args` (the window's START and END unless given) and `environment`, with a
 * stand-in gcloud first on PATH, which does `entries[i]` for the query of routes[i] (prints an
 * empty list for a route `entries` does not hold) and writes each argument vector it was given,
 * each argument on a line and a blank line after it. Answers the exit status, the printed lines,
 * the error output and those argument vectors.
 */
function run(
  entries: Record<number, Read>,
  environment: Record<string, string> = { LOGGING_PROJECT: project },
  args: readonly string[] = [start, end]
) {
  const dir = scratch();
  const log = join(dir, "gcloud.args");
  writeFileSync(log, "");
  const cases = routes.map((_, index) => {
    const read = entries[index] ?? [];
    const canned = join(dir, `route-${index}`);
    const ending = routeTerms(index);
    if ("error" in read) {
      writeFileSync(canned, read.error);
      return `  *${shellQuote(ending)}) cat ${shellQuote(canned)} >&2; exit 1 ;;`;
    }
    writeFileSync(canned, JSON.stringify(read.map(logged)));
    return `  *${shellQuote(ending)}) cat ${shellQuote(canned)} ;;`;
  });
  writeFileSync(
    join(dir, "gcloud"),
    `#!/bin/sh\nprintf '%s\\n' "$@" "" >>${shellQuote(log)}\ncase "$3" in\n${cases.join("\n")}\nesac\n`,
    { mode: 0o755 }
  );
  const ran = Bun.spawnSync([python(), script, ...args], {
    env: { PATH: `${dir}:${process.env.PATH ?? ""}`, ...environment },
    stdout: "pipe",
    stderr: "pipe",
  });
  const out = ran.stdout.toString();
  return {
    code: ran.exitCode,
    out: out === "" ? [] : out.replace(/\n$/, "").split("\n"),
    err: ran.stderr.toString(),
    calls: readFileSync(log, "utf8")
      .split("\n\n")
      .filter(Boolean)
      .map((call) => call.split("\n")),
  };
}

test("a read that reaches the 200000-entry limit prints its route incomplete, and the script exits 2 after every route", () => {
  // The limit counts every entry gcloud printed, the ones without elapsed_ms among them.
  const timed = Array<string>(30).fill(entry(0, every));
  const r = run({
    0: [...timed, ...Array<string>(200000 - timed.length).fill(entry(0, {}))],
    1: Array<string>(25).fill(entry(1, every)),
  });
  expect(r.err).toBe("");
  expect(r.out).toEqual([
    printf(windowFormat, start, end),
    `${head(0)} incomplete, the read reached the 200000-entry limit`,
    printf(routeFormat, ...fields(1), 25, 50, 50, 50, 1, 0, 1, 0),
    ...[2, 3, 4, 5].map((index) => printf(pendingFormat, ...fields(index), 0)),
  ]);
  expect(r.code).toBe(2);
});

test("a gcloud read that fails prints its route with gcloud's error on one line, every other route is still read, and the script exits 2", () => {
  const r = run({
    0: Array<string>(25).fill(entry(0, every)),
    2: {
      error:
        "ERROR: (gcloud.logging.read) PERMISSION_DENIED: the caller may not read the logs.\n  Retry with another account.\n",
    },
  });
  expect(r.err).toBe("");
  expect(r.out).toEqual([
    printf(windowFormat, start, end),
    printf(routeFormat, ...fields(0), 25, 50, 50, 50, 1, 0, 1, 0),
    printf(pendingFormat, ...fields(1), 0),
    `${head(2)} not read, gcloud exited 1: ERROR: (gcloud.logging.read) PERMISSION_DENIED: the caller may not read the logs. Retry with another account.`,
    ...[3, 4, 5].map((index) => printf(pendingFormat, ...fields(index), 0)),
  ]);
  expect(r.calls).toHaveLength(6);
  expect(r.code).toBe(2);
});

test("a gcloud that cannot start leaves every route not read, and the script exits 2", () => {
  // PATH holds an empty directory, so no gcloud is found; python3 runs by its absolute path.
  const r = run({}, { LOGGING_PROJECT: project, PATH: scratch() });
  expect(r.err).toBe("");
  expect(r.out[0]).toBe(printf(windowFormat, start, end));
  expect(r.out).toHaveLength(7);
  routes.forEach((_, index) => {
    expect(r.out[index + 1]).toStartWith(`${head(index)} not read, gcloud could not start: `);
  });
  expect(r.code).toBe(2);
});

test("each percentile is the value at rank ceil(p × n) of the n values in ascending order", () => {
  // The press record and p90_rank in packages/dispatch/e2e/acceptance/lib.sh read a percentile by
  // nearest rank. At these sizes index round(p × (n − 1)) picks another value: one rank low for the
  // 90th of 26, 28 and 29 values and the 99th of 70, and one rank high for the 50th of 28.
  const values = (index: number, n: number) => {
    const lines = [];
    for (let i = n; i >= 1; i--)
      lines.push(entry(index, { elapsed_ms: i, db_ms: i, db_wait_ms: 0, db_calls: 1 }));
    return lines;
  };
  const r = run({ 0: values(0, 26), 1: values(1, 29), 2: values(2, 70), 3: values(3, 28) });
  expect(r.err).toBe("");
  expect(r.out.slice(1, 5)).toEqual([
    printf(routeFormat, ...fields(0), 26, 13, 24, 26, 24, 0, 1, 0),
    printf(routeFormat, ...fields(1), 29, 15, 27, 29, 27, 0, 1, 0),
    printf(routeFormat, ...fields(2), 70, 35, 63, 70, 63, 0, 1, 0),
    printf(routeFormat, ...fields(3), 28, 14, 26, 28, 26, 0, 1, 0),
  ]);
  expect(r.code).toBe(0);
});

test("a database column takes its 90th percentile by nearest rank over the lines that carry it", () => {
  const lines = [];
  for (let i = 1; i <= 26; i++)
    lines.push(entry(0, { elapsed_ms: 50, db_ms: i, db_wait_ms: 0, db_calls: 1 }));
  for (let i = 0; i < 4; i++) lines.push(entry(0, { elapsed_ms: 50, db_wait_ms: 0, db_calls: 1 }));
  const r = run({ 0: lines });
  expect(r.err).toBe("");
  // Rank ceil(0.9 × 26) = 24 of the 26 present values.
  expect(r.out[1]).toBe(
    `${head(0)} n=30 p50=50 p90=50 p99=50 | db_ms p90=24 (4 left out) db_wait_ms p90=0 db_calls p90=1 | over 100 ms: 0`
  );
  expect(r.code).toBe(0);
});

test("a line without db_ms is left out of that column, which names how many it left out, and its p90 is the present values'", () => {
  const lines = [];
  for (let i = 1; i <= 25; i++)
    lines.push(entry(0, { elapsed_ms: 10 * i, db_ms: i, db_wait_ms: 0, db_calls: 1 }));
  for (let i = 26; i <= 30; i++)
    lines.push(entry(0, { elapsed_ms: 10 * i, db_wait_ms: 0, db_calls: 1 }));
  const r = run({ 0: lines });
  expect(r.err).toBe("");
  // The p90 of the 25 present values 1..25 is 23 (rank ceil(0.9 × 25) = 23); the five lines
  // without db_ms counted as 0 would make it 22.
  expect(r.out[1]).toBe(
    `${head(0)} n=30 p50=150 p90=270 p99=300 | db_ms p90=23 (5 left out) db_wait_ms p90=0 db_calls p90=1 | over 100 ms: 20`
  );
  expect(r.code).toBe(0);
});

test("a column that no line carries prints n/a", () => {
  const r = run({ 0: Array<string>(25).fill(entry(0, { elapsed_ms: 50, db_ms: 1, db_calls: 1 })) });
  expect(r.err).toBe("");
  expect(r.out[1]).toBe(
    `${head(0)} n=25 p50=50 p90=50 p99=50 | db_ms p90=1 db_wait_ms p90=n/a (25 left out) db_calls p90=1 | over 100 ms: 0`
  );
  expect(r.code).toBe(0);
});

/** The forms of a route's lines a row reads, each with the label its row names: the text lines of
 *  the build before the JSON line, this build's JSON lines, and a window across the rollout that
 *  holds both, every other line in each. */
const encodings = [
  ["the text lines of the build before", "text"],
  ["the JSON lines the server writes now", "json"],
  ["a window that holds both", "both"],
] as const;

/** The form of the line at `place` of a row's lines in `encoding`. */
function formAt(encoding: Encoding | "both", place: number): Encoding {
  if (encoding !== "both") return encoding;
  return place % 2 === 0 ? "text" : "json";
}

/** 41 lines of routes[0] that carry every key, in `encoding`, whose line is the earlier format's
 *  `n=41 p50=210 p90=370 p99=410 | db_ms p90=37 db_wait_ms p90=74 db_calls p90=111 |
 *  over 100 ms: 31`. */
function everyKey(encoding: Encoding | "both"): string[] {
  const lines = [];
  for (let i = 41; i >= 1; i--) {
    lines.push(
      entry(
        0,
        { elapsed_ms: 10 * i, db_ms: i, db_wait_ms: 2 * i, db_calls: 3 * i },
        formAt(encoding, i)
      )
    );
  }
  return lines;
}

for (const [label, encoding] of encodings) {
  test(`a route whose lines carry every key prints the line of the earlier format, and each read asks for its route's window in LOGGING_PROJECT: ${label}`, () => {
    const r = run({ 0: everyKey(encoding) });
    expect(r.err).toBe("");
    expect(r.out).toEqual([
      printf(windowFormat, start, end),
      printf(routeFormat, ...fields(0), 41, 210, 370, 410, 37, 74, 111, 31),
      ...[1, 2, 3, 4, 5].map((index) => printf(pendingFormat, ...fields(index), 0)),
    ]);
    expect(r.code).toBe(0);
    expect(r.calls).toEqual(
      routes.map((_, index) => [
        "logging",
        "read",
        'resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" ' +
          `AND timestamp>="${start}" AND timestamp<"${end}" ` +
          'AND (textPayload:"msg=\\"dispatch: request\\"" OR jsonPayload.message="dispatch: request") ' +
          `AND ${routeTerms(index)}`,
        `--project=${project}`,
        "--limit=200000",
        "--format=json",
      ])
    );
  });
}

// The filter can hand back lines it matched in another field, as a quoted user agent, so a route's
// lines are those whose own members name its method and route, and for the web app web_build.
test("a route counts only the lines whose own members are its method and route, read by name in either form: no line of another route, method or message, no web app line without web_build, and no field inside a quoted user agent", () => {
  const r = run({
    0: [
      ...everyKey("both"),
      entry(1, every, "json"),
      entry(1, every),
      entry(5, every, "json"),
      entry(5, every),
      'msg="dispatch: request used the previous shared token" method=GET route=/api/v1/asks/{id} elapsed_ms=9000 web_build=test',
      JSON.stringify({
        severity: "WARNING",
        message: "dispatch: request used the previous shared token",
        method: "GET",
        route: "/api/v1/asks/{id}",
        elapsed_ms: 9000,
        web_build: "test",
      }),
      'msg="dispatch: request" method=GET route=/api/v1/asks/{id} user_agent="x elapsed_ms=9000 db_ms=9000" status=200 web_build=test',
      entry(0, { user_agent: "x elapsed_ms=9000 db_ms=9000" }, "json"),
    ],
  });
  expect(r.err).toBe("");
  expect(r.out[1]).toBe(printf(routeFormat, ...fields(0), 41, 210, 370, 410, 37, 74, 111, 31));
  expect(r.code).toBe(0);
});

test("a route with fewer than 20 lines that carry elapsed_ms is pending, and one with 20 is not", () => {
  const r = run({
    0: [
      ...Array<string>(19).fill(entry(0, every)),
      ...Array<string>(3).fill(entry(0, { db_ms: 1 })),
    ],
    1: Array<string>(20).fill(entry(1, every)),
  });
  expect(r.err).toBe("");
  expect(r.out[1]).toBe(printf(pendingFormat, ...fields(0), 19));
  expect(r.out[2]).toBe(printf(routeFormat, ...fields(1), 20, 50, 50, 50, 1, 0, 1, 0));
  expect(r.code).toBe(0);
});

for (const encoding of ["text", "json"] as const) {
  test(`a line whose elapsed_ms holds no number is not counted: a ${encoding} line`, () => {
    const r = run({
      0: [
        ...Array<string>(19).fill(entry(0, every, encoding)),
        entry(0, { elapsed_ms: "", db_ms: 1 }, encoding),
      ],
    });
    expect(r.err).toBe("");
    expect(r.out[1]).toBe(printf(pendingFormat, ...fields(0), 19));
    expect(r.code).toBe(0);
  });
}

for (const [state, environment] of [
  ["unset", {}],
  ["empty", { LOGGING_PROJECT: "" }],
] as const) {
  test(`an ${state} LOGGING_PROJECT is refused in one line with exit 2, and nothing is read`, () => {
    const r = run({}, environment);
    expect(r.err).toBe("required environment variable LOGGING_PROJECT is unset or empty\n");
    expect(r.out).toEqual([]);
    expect(r.calls).toEqual([]);
    expect(r.code).toBe(2);
  });
}

for (const [given, args] of [
  ["no arguments", []],
  ["only START", [start]],
] as const) {
  test(`a run with ${given} is refused with the usage line and exit 2, and nothing is read`, () => {
    const r = run({}, { LOGGING_PROJECT: project }, args);
    expect(r.err).toBe(
      "usage: LOGGING_PROJECT=<project of the container logs> python3 c-server-production-route-p90.py START END\n"
    );
    expect(r.out).toEqual([]);
    expect(r.calls).toEqual([]);
    expect(r.code).toBe(2);
  });
}
