import { beforeEach, expect, setDefaultTimeout, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fileLimit, spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { SCRIPT_RUN } from "./test-limit";
import {
  coverageOf,
  flagAt,
  flagsFor,
  OWN_LABEL,
  RUNS,
  runIn,
  termsOfOutput,
} from "./visible-world-fixtures";

fileLimit(60_000);
setDefaultTimeout(60_000);
beforeEach(() => useRowGuard(60_000));

const works = {
  dispatch: temporaryDirectory("visible-world-dispatch", { real: true }),
};

const database = "run_0123456789abcdef";
const dumpSource = `database ${database}`;
const dispatchServer = "postgresql://rig@127.0.0.1:5433/postgres";
const plainCaseRuns: readonly (readonly [string, string])[] = [
  ["controller-p0-claude-head-1", "0123456789abcdef"],
];

const copyBlock = (table: string, ...rows: string[]) => [
  `COPY ${table} (id, title) FROM stdin;`,
  ...rows,
  "\\.",
];
const pgDump = (...sections: readonly string[][]) =>
  [
    "--",
    "-- PostgreSQL database dump",
    "--",
    "",
    "\\restrict SyntheticDumpKey",
    "",
    "SET statement_timeout = 0;",
    "SET lock_timeout = 0;",
    "SET idle_in_transaction_session_timeout = 0;",
    "SET transaction_timeout = 0;",
    "SET client_encoding = 'UTF8';",
    "SET standard_conforming_strings = on;",
    "SELECT pg_catalog.set_config('search_path', '', false);",
    "SET check_function_bodies = false;",
    "SET xmloption = content;",
    "SET client_min_messages = warning;",
    "SET row_security = off;",
    "",
    ...sections.flat(),
    "",
    "-- PostgreSQL database dump complete",
    "",
    "\\unrestrict SyntheticDumpKey",
    "",
  ].join("\n");
const dumpCoverage = (out: string) => coverageOf(out).filter((row) => row.source === dumpSource);
const wholeDumpRead = (dump: string, flags: boolean[], complete = true) => ({
  source: dumpSource,
  bytesRead: dump.length,
  expectedBytes: dump.length,
  complete,
  protectedTermFlags: flags,
});
function tableRead(table: string, rows: string[], flags: boolean[]) {
  const bytesRead = rows.reduce((bytes, row) => bytes + row.length + 1, 0);
  return {
    source: dumpSource,
    table,
    bytesRead,
    expectedBytes: bytesRead,
    complete: true,
    protectedTermFlags: flags,
  };
}

function searchGivenDispatch(
  name: string,
  postgres: string,
  given: string,
  { fail = false, dump = pgDump(copyBlock("public.issues", "1\tablate-head")), runs = RUNS } = {}
) {
  const work = path.join(works.dispatch, name);
  const run = runIn(work, { "dispatch.json": JSON.stringify({ postgres, database }) }, runs);
  const bin = path.join(work, "bin");
  const record = path.join(work, "dump-args");
  mkdirSync(bin);
  const dumpFile = path.join(work, "dump.sql");
  writeFileSync(dumpFile, dump, "latin1");
  writeFileSync(
    path.join(bin, /^postgres(?:ql)?:\/\//.test(postgres) ? "pg_dump" : "docker"),
    `#!/bin/sh
printf '%s\\n' "\${PGPASSWORD-<unset>}" "\${SKILL_SCENARIOS_POSTGRES_URL-<unset>}" "$@" > "$DUMP_RECORD"
cat "$DUMP_FILE"
if [ "$DUMP_FAIL" = 1 ]; then
  printf 'pg_dump: connection refused synthetic-dump-error-value\\n' >&2
  exit 1
fi
`,
    { mode: 0o755 }
  );
  const result = spawnWithin(
    { ...SCRIPT_RUN, part: "visible-world.ts --live" },
    [process.execPath, path.join(import.meta.dir, "visible-world.ts"), run, "--live"],
    {
      env: {
        ...process.env,
        PATH: `${bin}:${process.env.PATH}`,
        PGPASSWORD: undefined,
        SKILL_SCENARIOS_POSTGRES_URL: given,
        DUMP_RECORD: record,
        DUMP_FILE: dumpFile,
        DUMP_FAIL: fail ? "1" : "0",
      },
    }
  );
  return {
    code: result.exitCode,
    out: result.stdout.toString(),
    err: result.stderr.toString(),
    record: readFileSync(record, "utf8").trimEnd().split("\n"),
  };
}

function withPassword(base: string, password: string) {
  const url = new URL(base);
  url.password = password;
  return url.toString();
}

// If this test fails because it is brittle, delete it.
test.each([
  ["matching", withPassword("postgresql://rig@127.0.0.1:5433/other", "p@ss"), "p@ss"],
  ["query password", "postgres://rig@127.0.0.1:5433/other?%70assword=p+ss", "p+ss"],
  [
    "query endpoint",
    withPassword("postgres://other@localhost/other?host=127.0.0.1&port=5433&user=rig", "p@ss"),
    "p@ss",
  ],
  ["different host", withPassword("postgres://rig@localhost:5433/other", "unrelated"), "<unset>"],
  ["different port", withPassword("postgres://rig@127.0.0.1:5432/other", "unrelated"), "<unset>"],
  ["different user", withPassword("postgres://other@127.0.0.1:5433/other", "unrelated"), "<unset>"],
])("live Dispatch uses pg_dump on PATH with a %s server URL", (name, given, password) => {
  const { code, out, record } = searchGivenDispatch(
    name,
    "postgres://rig@127.0.0.1:5433/postgres?dbname=other&sslmode=disable",
    given
  );
  expect(code).toBe(1);
  expect(coverageOf(out)).toContainEqual(
    expect.objectContaining({
      source: dumpSource,
      complete: true,
      protectedTermFlags: flagsFor(out, "ablate-head", "ablate"),
    })
  );
  expect(flagAt(out, dumpSource, OWN_LABEL)).toBe(true);
  expect(out).not.toContain("UNKNOWN dispatch:");
  expect(record).toEqual([
    password,
    "<unset>",
    "--data-only",
    `--dbname=postgres://rig@127.0.0.1:5433/${database}?sslmode=disable`,
  ]);
});

test.each([
  ["pg_dump", dispatchServer],
  ["Docker", "synthetic-postgres"],
])("a failed %s Dispatch dump is UNKNOWN without partial hits or stderr", (route, postgres) => {
  const { code, out, err, record } = searchGivenDispatch(`failed-${route}`, postgres, "", {
    fail: true,
  });
  expect(code).toBe(3);
  expect(out.split("\n").filter((line) => line.startsWith("UNKNOWN dispatch:"))).toEqual([
    `UNKNOWN dispatch: pg_dump of ${database} failed`,
  ]);
  expect(out).toContain("hits: 0");
  for (const secret of ["connection refused", "synthetic-dump-error-value"])
    expect(out + err).not.toContain(secret);
  if (route === "Docker")
    expect(record.slice(2)).toEqual([
      "exec",
      "synthetic-postgres",
      "pg_dump",
      "-U",
      "postgres",
      "--data-only",
      database,
    ]);
});

test.each(["table", "sequence"] as const)(
  "Dispatch ignores a protected plain-word case in pg_dump %s framing",
  (form) => {
    const rows = ["1\tordinary data"];
    const table = form === "table" ? "public.issue_claude_computed" : "public.issues";
    const sections = [
      ["--", `-- Data for Name: ${table}; Type: TABLE DATA; Schema: public; Owner: postgres`, "--"],
      copyBlock(table, ...rows),
    ];
    if (form === "sequence")
      sections.push(["SELECT pg_catalog.setval('public.issue_claude_id_seq', 1, true);"]);
    const dump = pgDump(...sections);
    expect(dump).toMatch(/[-_]claude[-_]/);
    const { code, out } = searchGivenDispatch(form, dispatchServer, "", {
      dump,
      runs: plainCaseRuns,
    });
    expect(code).toBe(3);
    expect(out).toContain("hits: 0");
    expect(out).not.toContain("UNKNOWN dispatch:");
    const flags = flagsFor(out);
    expect(dumpCoverage(out)).toEqual([tableRead(table, rows, flags), wholeDumpRead(dump, flags)]);
  }
);

test("Dispatch row flags are sensitive and deduplicated per term per table", () => {
  const issues = [
    "1\tsynthetic-row-prefix retro-thread synthetic-row-suffix",
    "2\tretro-thread retro-thread",
  ];
  const comments = ["1\tretro-thread", "2\tretro-thread"];
  const labels = ["1\tordinary label"];
  const dump = pgDump(
    copyBlock("public.issues", ...issues),
    copyBlock("public.comments", ...comments),
    copyBlock("public.labels", ...labels),
    copyBlock("public.issues", "3\tretro-thread")
  );
  const { code, out, err } = searchGivenDispatch("row-flags", dispatchServer, "", { dump });
  const flags = flagsFor(out, "retro-thread");
  expect(code).toBe(1);
  expect(out).toMatch(/^hits: 2 \(dispatch 2\)$/m);
  expect(out).not.toMatch(/^dispatch\t/m);
  expect(out).not.toContain("UNKNOWN dispatch:");
  expect(dumpCoverage(out)).toEqual([
    tableRead("public.issues", [...issues, "3\tretro-thread"], flags),
    tableRead("public.comments", comments, flags),
    tableRead("public.labels", labels, flagsFor(out)),
    wholeDumpRead(dump, flags),
  ]);
  for (const value of [
    ...issues,
    ...comments,
    ...labels,
    "synthetic-row-prefix",
    "synthetic-row-suffix",
  ])
    expect(out + err).not.toContain(value);
});

test("Dispatch finds a later row after matching schema framing without flagging a clean table", () => {
  const clean = ["1\tordinary data"];
  const protectedRows = ["1\tsynthetic-later-prefix run-claude-1 synthetic-later-suffix"];
  const dump = pgDump(
    ["-- Data for Name: issue_claude_computed; Type: TABLE DATA; Schema: public; Owner: postgres"],
    copyBlock("public.issue_claude_computed", ...clean),
    ["SELECT pg_catalog.setval('public.issue_claude_id_seq', 1, true);"],
    copyBlock("public.notes", ...protectedRows)
  );
  const { code, out, err } = searchGivenDispatch("later-row", dispatchServer, "", {
    dump,
    runs: plainCaseRuns,
  });
  const flags = flagsFor(out, "-claude-");
  expect(code).toBe(1);
  expect(out).toMatch(/^hits: 1 \(dispatch 1\)$/m);
  expect(dumpCoverage(out)).toEqual([
    tableRead("public.issue_claude_computed", clean, flagsFor(out)),
    tableRead("public.notes", protectedRows, flags),
    wholeDumpRead(dump, flags),
  ]);
  for (const value of [...protectedRows, "synthetic-later-prefix", "synthetic-later-suffix"])
    expect(out + err).not.toContain(value);
});

test("Dispatch searches comment, SET, setval, COPY-header and restriction text inside COPY rows", () => {
  const rows = {
    "public.comments": "-- ablate",
    "public.settings": "SET client_encoding = 'ablate';",
    "public.sequences": "SELECT pg_catalog.setval('public.ablate_seq', 1, true);",
    "public.headers": "COPY public.ablate (title) FROM stdin;",
    "public.restrictions": "\\restrict ablate",
  };
  const dump = pgDump(...Object.entries(rows).map(([table, row]) => copyBlock(table, row)));
  const { code, out, err } = searchGivenDispatch("shaped-rows", dispatchServer, "", { dump });
  const flags = flagsFor(out, "ablate");
  expect(code).toBe(1);
  expect(out).toMatch(/^hits: 5 \(dispatch 5\)$/m);
  expect(out).not.toContain("UNKNOWN dispatch:");
  expect(dumpCoverage(out)).toEqual([
    ...Object.entries(rows).map(([table, row]) => tableRead(table, [row], flags)),
    wholeDumpRead(dump, flags),
  ]);
  for (const row of Object.values(rows)) expect(out + err).not.toContain(row);
});

test("Dispatch reports an unterminated COPY block as UNKNOWN", () => {
  const dump = "COPY public.issues (id, title) FROM stdin;\n1\tordinary data\n";
  const { code, out, err } = searchGivenDispatch("unterminated", dispatchServer, "", { dump });
  expect(code).toBe(3);
  expect(out).toContain("hits: 0");
  expect(out).toContain(
    `UNKNOWN dispatch: ${dumpSource} COPY table public.issues has no terminator`
  );
  expect(dumpCoverage(out)).toEqual([
    {
      source: dumpSource,
      table: "public.issues",
      bytesRead: "1\tordinary data\n".length,
      expectedBytes: null,
      complete: false,
      protectedTermFlags: flagsFor(out),
    },
    wholeDumpRead(dump, flagsFor(out), false),
  ]);
  expect(out + err).not.toContain("ordinary data");
});

test("Dispatch reports INSERT-form output as UNKNOWN without printing its contents", () => {
  const statement = "INSERT INTO public.issues VALUES (1, 'synthetic-insert-value');";
  const dump = pgDump([statement]);
  const { code, out, err } = searchGivenDispatch("inserts", dispatchServer, "", { dump });
  expect(code).toBe(3);
  expect(out).toContain("hits: 0");
  expect(out).toMatch(/^UNKNOWN dispatch: .* unexpected dump lines, first at line \d+$/m);
  expect(dumpCoverage(out)).toEqual([wholeDumpRead(dump, flagsFor(out), false)]);
  for (const value of [statement, "synthetic-insert-value"]) expect(out + err).not.toContain(value);
});

test("Dispatch keeps unexpected outside-block SQL UNKNOWN while a protected row still rejects", () => {
  const unexpected = [
    "ALTER TABLE public.issues ADD COLUMN synthetic_unexpected_column text;",
    "SELECT pg_catalog.set_config('application_name', 'synthetic-unexpected-value', false);",
    "SET application_name = 'synthetic-unexpected-setting';",
  ];
  const rows = ["1\tsynthetic-protected-prefix retro-thread synthetic-protected-suffix"];
  const dump = pgDump(unexpected, copyBlock("public.issues", ...rows));
  const { code, out, err } = searchGivenDispatch("unexpected", dispatchServer, "", { dump });
  const flags = flagsFor(out, "retro-thread");
  expect(code).toBe(1);
  expect(out).toMatch(/^hits: 1 \(dispatch 1\)$/m);
  expect(out).toMatch(/^UNKNOWN dispatch: .* has 3 unexpected dump lines, first at line \d+$/m);
  expect(dumpCoverage(out)).toEqual([
    tableRead("public.issues", rows, flags),
    wholeDumpRead(dump, flags, false),
  ]);
  for (const value of [
    ...unexpected,
    ...rows,
    "synthetic-protected-prefix",
    "synthetic-protected-suffix",
  ])
    expect(out + err).not.toContain(value);
});

test("Dispatch preserves a protected row hit when its COPY terminator is missing", () => {
  const dump = "COPY public.issues (id, title) FROM stdin;\n1\tretro-thread\n";
  const { code, out } = searchGivenDispatch("unterminated-hit", dispatchServer, "", { dump });
  expect(code).toBe(1);
  expect(out).toMatch(/^hits: 1 \(dispatch 1\)$/m);
  expect(out).toContain(
    `UNKNOWN dispatch: ${dumpSource} COPY table public.issues has no terminator`
  );
  expect(dumpCoverage(out)).toContainEqual(
    expect.objectContaining({
      table: "public.issues",
      complete: false,
      protectedTermFlags: flagsFor(out, "retro-thread"),
    })
  );
  expect(dumpCoverage(out)).toContainEqual(
    wholeDumpRead(dump, flagsFor(out, "retro-thread"), false)
  );
});

test.each([
  ["SQL", "ALTER TABLE public.issues ADD COLUMN synthetic_unexpected_column text;\n"],
  ["restriction", "\\restrict FirstKey\n\\unrestrict SecondKey\n"],
  ["final line", "COPY public.issues (id, title) FROM stdin;\n1\tordinary data\n\\."],
] as const)(
  "Dispatch keeps unrecognized or incomplete %s framing UNKNOWN without a row hit",
  (form, body) => {
    const { code, out, err } = searchGivenDispatch(`invalid-${form}`, dispatchServer, "", {
      dump: body,
    });
    expect(code).toBe(3);
    expect(out).toContain("hits: 0");
    expect(out).toContain("UNKNOWN dispatch:");
    expect(dumpCoverage(out)).toContainEqual(wholeDumpRead(body, flagsFor(out), false));
    expect(out + err).not.toContain(body.trim());
  }
);

test("Dispatch does not join separate rows into a protected path", () => {
  const name = "separate-row\npath";
  const protectedPath = path.join(works.dispatch, name, "maps");
  const rows = protectedPath.split("\n");
  const dump = pgDump(copyBlock("public.notes", ...rows));
  const { code, out } = searchGivenDispatch(name, dispatchServer, "", { dump });
  expect(termsOfOutput(out)).toContainEqual({
    kind: "map",
    own: false,
    text: protectedPath,
  });
  expect(code).toBe(3);
  expect(out).toContain("hits: 0");
  expect(out).not.toContain("UNKNOWN dispatch:");
  const flags = flagsFor(out);
  expect(dumpCoverage(out)).toEqual([
    tableRead("public.notes", rows, flags),
    wholeDumpRead(dump, flags),
  ]);
});
