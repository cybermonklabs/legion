import { beforeAll, describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { basename, dirname, join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

// pending-relay-predicate.sh run on the fixtures of testdata/pending-relay-predicate/, whose
// README says what each line holds and which capture of the real handlers it comes from. Each
// case runs the script on every form of its input (slog text, JSON lines, Cloud Logging entries)
// and holds its whole answer and its exit. The cut, unparsed, empty and joined inputs are made
// here from those fixtures, in this file's temporary directory.

const script = join(import.meta.dir, "..", "pending-relay-predicate.sh");
const data = join(import.meta.dir, "testdata", "pending-relay-predicate");
const dir = temporaryDirectory("pending-relay-predicate-test");
const fixture = (name: string) => join(data, name);
const made = (name: string) => join(dir, name);
const read = (name: string) => readFileSync(fixture(name), "utf8");
const forms = (stem: string) => [fixture(`${stem}.txt`), fixture(`${stem}.jsonl`)];

// Text of the inputs that no answer, stdout, stderr or projection may hold: the caller, the
// host, the address, the peer, the user agent, a path's record id, the load balancer's URL and
// the text a made line puts inside a value.
const personal = [
  "redacted@example.com",
  "example.com",
  "198.51.100.7",
  "203.0.113.8",
  "redacted user agent",
  "record-000",
  "dispatch.example",
  "probe",
];

// The captured text line, and the same line cut where a file read while Dispatch writes it may
// end: inside a quoted value, inside the message, inside the route, and before the status.
const textLine = read("captured-text.txt").trimEnd();
const cutAt = (marker: string) => textLine.slice(0, textLine.indexOf(marker) + marker.length);
const cutInUserAgent = cutAt('user_agent="redacted');

beforeAll(() => {
  // An input of whole fixtures, one after another.
  const concatenate = (name: string, ...parts: string[]) =>
    writeFileSync(made(name), parts.map((part) => read(part)).join(""));
  const captured = { txt: "captured-text.txt", jsonl: "captured-json.jsonl" };
  for (const form of ["txt", "jsonl"] as const) {
    concatenate(`legacy-409-beside-good.${form}`, captured[form], `legacy-409.${form}`);
    concatenate(`refused-with-success.${form}`, `refused.${form}`, captured[form]);
    concatenate(`dismiss-beside-good.${form}`, `dismiss.${form}`, captured[form]);
  }
  writeFileSync(made("empty.txt"), "");
  writeFileSync(made("empty.json"), "[]\n");
  writeFileSync(made("cut-in-user-agent.txt"), `${cutInUserAgent}\n`);
  writeFileSync(made("cut-in-message.txt"), `${cutAt('msg="dispatch: req')}\n`);
  writeFileSync(made("cut-in-route.txt"), `${cutAt("route=/api/v1/cred")}\n`);
  writeFileSync(
    made("cut-before-status.txt"),
    `${cutAt('user_agent="redacted user agent/1.0"')}\n`
  );
  writeFileSync(
    made("cut-text-payload.jsonl"),
    `${JSON.stringify({ textPayload: cutInUserAgent, timestamp: "2026-12-08T12:20:51.539Z" })}\n`
  );
  writeFileSync(
    made("malformed.json"),
    read("cloud-text-payload-good-v1.json").trimEnd().slice(0, -1)
  );
  const jsonLine = read("captured-json.jsonl");
  writeFileSync(
    made("malformed.jsonl"),
    `${jsonLine.slice(0, jsonLine.indexOf('"user_agent"'))}\n`
  );
  writeFileSync(
    made("field-in-value.txt"),
    `${textLine.replace(
      'user_agent="redacted user agent/1.0"',
      'user_agent="probe status=409 route=/api/v2/credential-requests pending_continuation_left=true"'
    )}\n`
  );
});

// The run needs bun on its PATH, for lib/pending-relay-predicate.ts.
const PATH = `${dirname(process.execPath)}:${process.env.PATH ?? "/usr/bin:/bin"}`;

function predicate(args: string[]): { code: number; stdout: string; stderr: string } {
  const run = Bun.spawnSync(["bash", script, ...args], {
    env: { ...process.env, PATH },
    stdout: "pipe",
    stderr: "pipe",
  });
  const answer = {
    code: run.exitCode,
    stdout: run.stdout.toString(),
    stderr: run.stderr.toString(),
  };
  for (const text of personal) {
    expect(answer.stdout).not.toContain(text);
    expect(answer.stderr).not.toContain(text);
  }
  return answer;
}

interface Answer {
  verdict: "pass" | "fail" | "pending" | "evidence_failed";
  qualifying_200: number;
  statuses: Record<string, number>;
  skipped: number;
  violations: Array<{ record: number; reason: string; field?: string }>;
  evidence_failures: Array<{ record: number | null; reason: string; code?: string }>;
  expected: { rows: number; pages: number } | null;
}

interface Case {
  name: string;
  /** What the case adds to its name, where one name has several cases. */
  note?: string;
  inputs: string[];
  args?: string[];
  code: number;
  answer: Partial<Answer> & Pick<Answer, "verdict">;
}

const expected = ["--expected-rows", "251", "--expected-pages", "3"];
const onePass = { verdict: "pass", qualifying_200: 1, statuses: { "200": 1 } } as const;
const failsOnce = (violation: Answer["violations"][number]): Case["answer"] => ({
  verdict: "fail",
  statuses: { "200": 1 },
  violations: [violation],
});
const textCut: Case["answer"] = {
  verdict: "evidence_failed",
  evidence_failures: [{ record: 1, reason: "text_cut" }],
};

const cases: Case[] = [
  {
    name: "good_v1",
    inputs: [
      fixture("captured-text.txt"),
      fixture("captured-json.jsonl"),
      fixture("captured-cloud.jsonl"),
    ],
    args: expected,
    code: 0,
    answer: onePass,
  },
  {
    name: "good_v1",
    note: "in Cloud Logging entries beside a load balancer's",
    inputs: [
      fixture("cloud-text-payload-good-v1.json"),
      fixture("cloud-json-payload-good-v1.json"),
    ],
    args: expected,
    code: 0,
    answer: { ...onePass, skipped: 1 },
  },
  { name: "good_v2_first", inputs: forms("v2"), code: 0, answer: onePass },
  {
    name: "good_v2_last",
    note: "with the whole list's rows and pages",
    inputs: forms("v2"),
    args: expected,
    code: 0,
    answer: onePass,
  },
  {
    name: "legacy_409",
    inputs: forms("legacy-409"),
    code: 1,
    answer: {
      verdict: "fail",
      statuses: { "409": 1 },
      violations: [{ record: 1, reason: "status_409" }],
    },
  },
  {
    name: "legacy_409",
    note: "beside a good line",
    inputs: [made("legacy-409-beside-good.txt"), made("legacy-409-beside-good.jsonl")],
    args: expected,
    code: 1,
    answer: {
      verdict: "fail",
      qualifying_200: 1,
      statuses: { "200": 1, "409": 1 },
      violations: [{ record: 2, reason: "status_409" }],
    },
  },
  {
    name: "legacy_409",
    note: "in Cloud Logging entries beside a good one and a load balancer's",
    inputs: [
      fixture("cloud-text-payload-legacy-409.jsonl"),
      fixture("cloud-json-payload-legacy-409.jsonl"),
    ],
    args: expected,
    code: 1,
    answer: {
      verdict: "fail",
      qualifying_200: 1,
      statuses: { "200": 1, "409": 1 },
      skipped: 1,
      violations: [{ record: 2, reason: "status_409" }],
    },
  },
  {
    name: "rows_one_short",
    inputs: forms("rows-one-short"),
    args: expected,
    code: 1,
    answer: failsOnce({ record: 1, reason: "rows_mismatch" }),
  },
  {
    name: "rows_one_short",
    note: "with no expected values, which alone catch a short count",
    inputs: forms("rows-one-short"),
    code: 0,
    answer: onePass,
  },
  {
    name: "pages_wrong",
    inputs: forms("pages-wrong"),
    args: expected,
    code: 1,
    answer: failsOnce({ record: 1, reason: "pages_mismatch" }),
  },
  {
    name: "continuation_left",
    inputs: forms("continuation-left"),
    code: 1,
    answer: failsOnce({ record: 1, reason: "continuation_left" }),
  },
  {
    name: "fields_absent",
    inputs: forms("fields-absent"),
    code: 1,
    answer: failsOnce({ record: 1, reason: "fields_absent" }),
  },
  {
    name: "real_old_envelope",
    inputs: [fixture("real-predeploy-text-payload.json")],
    code: 1,
    answer: failsOnce({ record: 1, reason: "fields_absent" }),
  },
  {
    name: "field_absent",
    inputs: forms("field-absent"),
    code: 1,
    answer: failsOnce({ record: 1, reason: "field_absent", field: "pending_pages" }),
  },
  {
    name: "no_pages",
    inputs: forms("no-pages"),
    code: 1,
    answer: failsOnce({ record: 1, reason: "no_pages" }),
  },
  {
    name: "bad_type",
    inputs: forms("bad-type"),
    code: 1,
    answer: {
      verdict: "fail",
      statuses: { "200": 1 },
      violations: [
        { record: 1, reason: "bad_type", field: "pending_rows" },
        { record: 1, reason: "bad_type", field: "pending_continuation_left" },
      ],
    },
  },
  {
    name: "refused_only",
    inputs: forms("refused"),
    code: 3,
    answer: { verdict: "pending", statuses: { "403": 1, "499": 1, "503": 1 } },
  },
  {
    name: "refused_with_success",
    inputs: [made("refused-with-success.txt"), made("refused-with-success.jsonl")],
    args: expected,
    code: 0,
    answer: { ...onePass, statuses: { "200": 1, "403": 1, "499": 1, "503": 1 } },
  },
  {
    name: "dismiss",
    inputs: forms("dismiss"),
    code: 3,
    answer: { verdict: "pending", skipped: 2 },
  },
  {
    name: "dismiss",
    note: "beside a good line",
    inputs: [made("dismiss-beside-good.txt"), made("dismiss-beside-good.jsonl")],
    args: expected,
    code: 0,
    answer: { ...onePass, skipped: 2 },
  },
  {
    name: "empty",
    inputs: [made("empty.txt"), made("empty.json")],
    code: 3,
    answer: { verdict: "pending" },
  },
  {
    name: "old_fields",
    inputs: forms("old-fields"),
    code: 1,
    answer: failsOnce({ record: 1, reason: "fields_absent" }),
  },
  {
    name: "read_failed",
    inputs: [made("no-such-file.txt")],
    code: 1,
    answer: {
      verdict: "evidence_failed",
      evidence_failures: [{ record: null, reason: "input_unreadable", code: "ENOENT" }],
    },
  },
  {
    name: "truncated",
    inputs: [
      made("cut-in-user-agent.txt"),
      made("cut-in-message.txt"),
      made("cut-in-route.txt"),
      made("cut-before-status.txt"),
      made("cut-text-payload.jsonl"),
    ],
    code: 1,
    answer: textCut,
  },
  {
    name: "malformed",
    inputs: [made("malformed.json")],
    code: 1,
    answer: {
      verdict: "evidence_failed",
      evidence_failures: [{ record: null, reason: "json_unparsed" }],
    },
  },
  {
    name: "malformed",
    note: "in one JSON line",
    inputs: [made("malformed.jsonl")],
    code: 1,
    answer: {
      verdict: "evidence_failed",
      evidence_failures: [{ record: 1, reason: "json_unparsed" }],
    },
  },
  {
    name: "field_in_value",
    note: "a quoted value that holds a status, a route and a continuation is one field",
    inputs: [made("field-in-value.txt")],
    args: expected,
    code: 0,
    answer: onePass,
  },
];

describe("pending-relay-predicate.sh", () => {
  for (const { name, note, inputs, args = [], code, answer } of cases) {
    for (const input of inputs) {
      test(`${name}${note === undefined ? "" : ` (${note})`}: ${basename(input)}`, () => {
        const run = predicate(["--input", input, ...args]);
        const want: Answer = {
          qualifying_200: 0,
          statuses: {},
          skipped: 0,
          violations: [],
          evidence_failures: [],
          expected: args.length === 0 ? null : { rows: 251, pages: 3 },
          ...answer,
        };
        expect(run.stdout.endsWith("\n") && !run.stdout.trimEnd().includes("\n")).toBe(true);
        expect({ code: run.code, answer: JSON.parse(run.stdout), stderr: run.stderr }).toEqual({
          code,
          answer: want,
          stderr: "",
        });
      });
    }
  }

  test("--redacted-out writes each selected record's time, method, route, status and three fields", () => {
    const out = made("redacted.jsonl");
    const time = "2026-12-08T12:20:51.539Z";
    const projection = (
      route: string,
      status: number,
      rows: number | null,
      pages: number | null,
      left: boolean | null
    ) => ({
      time,
      method: "GET",
      route: `/api/${route}/credential-requests`,
      status,
      pending_rows: rows,
      pending_pages: pages,
      pending_continuation_left: left,
    });
    expect(
      predicate(["--input", made("refused-with-success.txt"), "--redacted-out", out]).code
    ).toBe(0);
    const written = readFileSync(out, "utf8");
    expect(
      written
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line))
    ).toEqual([
      projection("v1", 403, null, null, null),
      projection("v2", 499, 100, 1, true),
      projection("v1", 503, 0, 0, false),
      projection("v1", 200, 251, 3, false),
    ]);
    // A Cloud Logging entry's timestamp stands in for a payload that names no time, and the
    // skipped load balancer's entry and the dismiss lines write nothing.
    expect(
      predicate(["--input", fixture("cloud-json-payload-good-v1.json"), "--redacted-out", out]).code
    ).toBe(0);
    const entry = readFileSync(out, "utf8");
    expect(entry).toBe(
      `${JSON.stringify({ ...projection("v1", 200, 251, 3, false), time: "2026-12-08T12:20:51.539514126Z" })}\n`
    );
    expect(predicate(["--input", fixture("dismiss.txt"), "--redacted-out", out]).code).toBe(3);
    const none = readFileSync(out, "utf8");
    expect(none).toBe("");
    for (const text of [...personal, "path", "host", "caller", "address", "peer", "user_agent"]) {
      expect(written + entry).not.toContain(text);
    }
  });

  test("--help prints the usage on stdout and exits 0", () => {
    const run = predicate(["--help"]);
    expect(run).toEqual({
      code: 0,
      stdout:
        "usage: scripts/e2e/pending-relay-predicate.sh --input <file> [--expected-rows <n> --expected-pages <n>] [--redacted-out <file>]\n",
      stderr: "",
    });
  });

  const input = fixture("captured-text.txt");
  for (const [why, args] of [
    ["no --input", []],
    ["--input with no value", ["--input"]],
    ["--expected-rows without --expected-pages", ["--input", input, "--expected-rows", "251"]],
    [
      "an expected value that is no whole number",
      ["--input", input, "--expected-rows", "x", "--expected-pages", "3"],
    ],
    ["an argument it does not take", ["--input", input, "--rows", "251"]],
    ["--input twice", ["--input", input, "--input", input]],
  ] as const) {
    test(`a usage error exits 2 with the usage on stderr and prints no answer: ${why}`, () => {
      const run = predicate([...args]);
      expect({ code: run.code, stdout: run.stdout }).toEqual({ code: 2, stdout: "" });
      expect(run.stderr).toContain("usage: scripts/e2e/pending-relay-predicate.sh --input <file>");
    });
  }
});
