import { beforeAll, describe, expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { runSteps } from "../../../scripts/contracts/steps";
import { FIXTURE_REGISTER, fileId, loadRegister } from "../../contracts/scripts/contracts-register";
import { replayDirectory } from "../../contracts/scripts/contracts-replay";
import { answer, cases, replay, routeOf } from "./contracts";
import { temporaryDirectories, temporaryDirectory } from "./temporary-directories";

// The rows of @legion/test-fixtures/contracts, the TypeScript twin of the Go package
// packages/envoy/contracttest, whose rows these mirror. The answer rows read the fixture contract,
// the document of the contracts-fixture entry of the fixture register: an open answer (Thing, GET
// /things/{id}), a closed one (Receipt, POST /things), an open set (Thing.state), a no-content
// answer (DELETE /things/{id}) and a text/plain one (GET /things/{id}/note). No command writes that
// document into the tree, so this file's setup runs the entry's emitter step, a Go program, through
// the fixture register with the code of `bun run contracts`, into a directory of its own.

const root = resolve(import.meta.dir, "../../..");
const FIXTURE = "contracts-fixture";
const DOCUMENT = `packages/contracts/generated/${FIXTURE}/openapi.json`;
const ROUTE_TABLE = "packages/test-fixtures/testdata/cases/answer-route.json";

/** What `answer` refused `body` with; the row fails where it took it. */
function refusal(document: object, method: string, path: string, status: number, body: unknown) {
  try {
    answer(document, method, path, status, body);
  } catch (error) {
    return error instanceof Error ? error.message : String(error);
  }
  throw new Error(`answer took ${method} ${path} ${status} ${JSON.stringify(body)}`);
}

describe("answer, on the fixture contract", () => {
  const out = temporaryDirectory("test-fixtures-contracts");
  let document: object;

  // The emitter's `go run` builds cold in a fresh Go cache, so the hook keeps a guard of its own.
  beforeAll(() => {
    const entry = loadRegister(root, FIXTURE_REGISTER).find((each) => fileId(each) === FIXTURE);
    if (entry === undefined) throw new Error(`the fixture register holds no ${FIXTURE} entry`);
    const steps = entry.steps
      .filter((step) => step.kind === "emitter")
      .map((step) => ({ ...step, entries: [entry.file] }));
    expect(runSteps(steps, root, out, { overlay: false })).toContain(DOCUMENT);
    document = JSON.parse(readFileSync(join(out, DOCUMENT), "utf8"));
  }, 240_000);

  test("takes a member an open schema does not declare", () => {
    answer(document, "GET", "/things/first", 200, {
      id: "first",
      count: 1,
      state: "new",
      label: { key: "colour" },
      added: true,
    });
  });

  // The negative control: an answer that removes additionalProperties before it checks takes the
  // added member, and this row fails.
  test("refuses a member a closed schema does not declare, naming it", () => {
    answer(document, "POST", "/things", 201, { id: "receipt", label: { key: "colour" } });
    expect(
      refusal(document, "POST", "/things", 201, {
        id: "receipt",
        label: { key: "colour" },
        added: true,
      })
    ).toContain("'added'");
    // Label is closed in the open answer too, as the document states it.
    const nested = refusal(document, "GET", "/things/first", 200, {
      id: "first",
      count: 1,
      state: "new",
      label: { key: "colour", added: 1 },
    });
    expect(nested).toContain("/label");
    expect(nested).toContain("'added'");
  });

  test.each([
    [
      "the open schema's missing member",
      "GET",
      "/things/first",
      200,
      { id: "first", state: "new" },
      ["'count'"],
    ],
    [
      "the open schema's mistyped member",
      "GET",
      "/things/first",
      200,
      { id: "first", count: "one", state: "new" },
      ["/count", "integer"],
    ],
    [
      "the closed schema's missing member",
      "POST",
      "/things",
      201,
      { label: { key: "colour" } },
      ["'id'"],
    ],
    [
      "the closed schema's mistyped member",
      "POST",
      "/things",
      201,
      { id: 7, label: { key: "colour" } },
      ["/id", "string"],
    ],
    [
      "a member's missing member",
      "POST",
      "/things",
      201,
      { id: "receipt", label: {} },
      ["/label", "'key'"],
    ],
  ] as const)("refuses %s, naming it", (_, method, path, status, body, named) => {
    const refused = refusal(document, method, path, status, body);
    for (const name of named) expect(refused).toContain(name);
  });

  test("takes a value of an open set its list does not name", () => {
    answer(document, "GET", "/things/first", 200, { id: "first", count: 1, state: "archived" });
    const refused = refusal(document, "GET", "/things/first", 200, {
      id: "first",
      count: 1,
      state: 2,
    });
    expect(refused).toContain("/state");
    expect(refused).toContain("string");
  });

  test("takes no body where the response declares no content", () => {
    answer(document, "DELETE", "/things/first", 204, null);
    const refused = refusal(document, "DELETE", "/things/first", 204, {});
    expect(refused).toContain("204");
    expect(refused).toContain("no content");
  });

  // The note is text/plain, a type the document declares: answer holds the body to its schema, a
  // string, as text, and not as an answer with no content, which takes no body.
  test("checks a non-JSON answer by its media type", () => {
    answer(document, "GET", "/things/first/note", 200, "a note");
    expect(refusal(document, "GET", "/things/first/note", 200, { note: "a note" })).toContain(
      "text/plain: the answer is no text"
    );
    const empty = refusal(document, "GET", "/things/first/note", 200, null);
    expect(empty).toContain("text/plain");
    expect(empty).toContain("no body");
    // A JSON answer is read as the JSON value it is: a string is no Thing.
    expect(refusal(document, "GET", "/things/first", 200, "a note")).toContain("application/json");
  });

  // The fixture contract with an application/json answer beside the note's text/plain. A Thing
  // holds to the JSON type alone, and a text, which is no Thing, to the text one; a text that
  // both types take holds to application/json, the first of the two in sorted order.
  test("returns the media type the body holds to, the first in sorted order that takes it", () => {
    const thing = { id: "first", count: 1, state: "new" };
    expect(answer(document, "GET", "/things/first", 200, thing)).toBe("application/json");
    expect(answer(document, "GET", "/things/first/note", 200, "a note")).toBe("text/plain");
    expect(answer(document, "DELETE", "/things/first", 204, null)).toBeUndefined();
    type Paths = Record<
      string,
      Record<string, { responses: Record<string, { content: Record<string, unknown> }> }>
    >;
    const withNoteAlso = (json: unknown) => {
      const derived = structuredClone(document) as { paths: Paths };
      const note = derived.paths["/things/{id}/note"]?.["get"]?.responses["200"];
      if (note === undefined) throw new Error("the fixture contract holds no note");
      note.content["application/json"] = json;
      return derived;
    };
    const { paths } = document as { paths: Paths };
    const withThing = withNoteAlso(
      paths["/things/{id}"]?.["get"]?.responses["200"]?.content["application/json"]
    );
    expect(answer(withThing, "GET", "/things/first/note", 200, thing)).toBe("application/json");
    expect(answer(withThing, "GET", "/things/first/note", 200, "a note")).toBe("text/plain");
    const withText = withNoteAlso({ schema: { type: "string" } });
    expect(answer(withText, "GET", "/things/first/note", 200, "a note")).toBe("application/json");
  });

  test("fails on an unknown operation, naming it", () => {
    for (const [method, path] of [
      ["PUT", "/things/first"],
      ["GET", "/nowhere"],
    ] as const) {
      const refused = refusal(document, method, path, 200, {});
      expect(refused).toContain(`${method} ${path}`);
      expect(refused).toContain("200");
    }
  });

  test("fails on an unknown status, naming it", () => {
    const refused = refusal(document, "GET", "/things/first", 404, {});
    expect(refused).toContain("GET /things/first");
    expect(refused).toContain("404");
  });

  // The fixture contract with GET /things/latest beside GET /things/{id}, which answers a Receipt:
  // an answer to /things/latest is held to the closed Receipt, not to the open Thing.
  test("holds a path to a literal template before a parameterized one", () => {
    const derived = structuredClone(document) as {
      paths: Record<string, Record<string, { responses: Record<string, unknown> }>>;
    };
    const created = derived.paths["/things"]?.["post"]?.responses["201"];
    derived.paths["/things/latest"] = { get: { responses: { "200": created } } };
    answer(derived, "GET", "/things/latest", 200, { id: "receipt", label: { key: "colour" } });
    expect(
      refusal(derived, "GET", "/things/latest", 200, { id: "latest", count: 1, state: "new" })
    ).toContain("'count'");
  });
});

/** The template the request of a case of the route table is on, or null: the input is a
 * document's paths, as templates and the methods each declares, and a request. */
function routeCase(input: unknown): string | null {
  const { paths, method, path } = input as {
    paths: Record<string, string[]>;
    method: string;
    path: string;
  };
  const operations = Object.fromEntries(
    Object.entries(paths).map(([template, methods]) => [
      template,
      Object.fromEntries(methods.map((each) => [each, {}])),
    ])
  );
  return routeOf(operations, method, path) ?? null;
}

// The harness's own table: the route rule answer runs, which Go's contracttest.Answer runs too and
// whose rows read this table through contracttest.Cases. Changing one case's want fails that case's
// row in both languages, naming the case.
describe("the route table", () => {
  cases("packages/test-fixtures/testdata/cases/answer-route.json", routeCase);
});

describe("cases", () => {
  const makeDirectory = temporaryDirectories("test-fixtures-contracts-cases");

  /** Runs `bun test` over `file`, a test file that calls `cases`, with `cwd` its working
   * directory, and returns what it printed and its exit code. */
  function run(cwd: string, file: string): { output: string; exitCode: number | null } {
    const done = Bun.spawnSync([process.execPath, "test", file], { cwd, env: process.env });
    return {
      output: `${done.stdout.toString()}${done.stderr.toString()}`,
      exitCode: done.exitCode,
    };
  }

  /** A repository of the row's own, a directory holding .git, with `table` as
   * testdata/cases/<rule>.json (none where it is null) and a test file that runs `cases` over it,
   * answering each case with its input; and what `bun test` over that file printed. */
  function runTable(
    rule: string,
    table: string | null
  ): { output: string; exitCode: number | null } {
    const repository = makeDirectory(rule);
    mkdirSync(join(repository, ".git"));
    const path = `testdata/cases/${rule}.json`;
    if (table !== null) {
      mkdirSync(dirname(join(repository, path)), { recursive: true });
      writeFileSync(join(repository, path), table);
    }
    writeFileSync(
      join(repository, "table.test.ts"),
      `import { cases } from ${JSON.stringify(join(import.meta.dir, "contracts.ts"))};\ncases(${JSON.stringify(path)}, (input) => input);\n`
    );
    return run(repository, "./table.test.ts");
  }

  // The twin of Go's TestCasesFailsNamingTheCase.
  test("fails the case whose answer is not its want, naming it", () => {
    const { output, exitCode } = runTable(
      "echo",
      JSON.stringify({
        rule: "echo",
        source: "packages/test-fixtures/src/contracts.test.ts#runTable",
        cases: [
          { name: "kept", input: { n: 1 }, want: { n: 1 } },
          { name: "changed", input: 2, want: 3 },
        ],
      })
    );
    expect(exitCode).not.toBe(0);
    // bun test names a row that failed and counts the rest: kept is the one that passed.
    expect(output).toContain(" 1 pass");
    expect(output).toContain(" 1 fail");
    expect(output).toContain("(fail) testdata/cases/echo.json > changed");
    expect(output).toContain('case "changed" of testdata/cases/echo.json: got 2, want 3');
  }, 60_000);

  const one = [{ name: "one", input: 1, want: 1 }];
  test.each([
    ["a missing table", "gone", null, "does not exist"],
    ["no JSON", "broken", '{"rule": "broken",', "is not JSON"],
    ["no object", "listed", "[1, 2]", "is malformed: it is no object"],
    [
      "a key the table does not know",
      "extra",
      JSON.stringify({ rule: "extra", source: "a.ts#b", cases: one, note: "x" }),
      "is malformed: it holds the key note",
    ],
    [
      "an empty source",
      "sourceless",
      JSON.stringify({ rule: "sourceless", source: " ", cases: one }),
      "is malformed: its source is no string",
    ],
    [
      "a rule that is not the file's name",
      "named",
      JSON.stringify({ rule: "other", source: "a.ts#b", cases: one }),
      "is malformed: its rule other is not its file's name",
    ],
    [
      "an empty cases list",
      "empty",
      JSON.stringify({ rule: "empty", source: "a.ts#b", cases: [] }),
      "is malformed: it holds no case",
    ],
    [
      "a case with no input",
      "inputless",
      JSON.stringify({ rule: "inputless", source: "a.ts#b", cases: [{ name: "one", want: null }] }),
      "is malformed: case 0: it has no input",
    ],
    [
      "a case with no want",
      "wantless",
      JSON.stringify({ rule: "wantless", source: "a.ts#b", cases: [{ name: "one", input: null }] }),
      "is malformed: case 0: it has no want",
    ],
    [
      "two cases of one name",
      "twice",
      JSON.stringify({ rule: "twice", source: "a.ts#b", cases: [...one, { ...one[0], input: 2 }] }),
      "is malformed: two cases are named one",
    ],
  ] as const)(
    "fails naming %s, and runs no case of it",
    (_, rule, table, says) => {
      const { output, exitCode } = runTable(rule, table);
      expect(exitCode).not.toBe(0);
      expect(output).toContain(`(fail) testdata/cases/${rule}.json > the case table`);
      expect(output).toContain(`case table testdata/cases/${rule}.json ${says}`);
      expect(output).toContain("0 pass");
    },
    60_000
  );

  // T30: packages/envoy holds a go.work of its own and no .git, and a test run from it finds the
  // repository's root past it, as Go's TestCasesFindsRepositoryPastNestedGoWorkspace does.
  test("finds a table by its repository path from a package's working directory", () => {
    const work = makeDirectory("package-cwd");
    const file = join(work, "route.test.ts");
    writeFileSync(
      file,
      `import { cases, routeOf } from ${JSON.stringify(join(import.meta.dir, "contracts.ts"))};
cases(${JSON.stringify(ROUTE_TABLE)}, (input) => {
  const { paths, method, path } = input as { paths: Record<string, string[]>; method: string; path: string };
  const operations = Object.fromEntries(
    Object.entries(paths).map(([template, methods]) => [template, Object.fromEntries(methods.map((each) => [each, {}]))])
  );
  return routeOf(operations, method, path) ?? null;
});
`
    );
    const { output, exitCode } = run(join(root, "packages/envoy"), file);
    const { cases: listed } = JSON.parse(readFileSync(join(root, ROUTE_TABLE), "utf8"));
    expect(output).toContain(` ${listed.length} pass`);
    expect(output).toContain(" 0 fail");
    expect(exitCode).toBe(0);
  }, 60_000);
});

describe("the replay pin directory table", () => {
  cases("packages/test-fixtures/testdata/cases/replay-directory.json", (input) => {
    if (typeof input !== "string") throw new Error("a pin is a string");
    return replayDirectory("example", input);
  });
});

function readReplayFixture(recording: Uint8Array): void {
  const value: unknown = JSON.parse(new TextDecoder().decode(recording));
  if (
    value === null ||
    typeof value !== "object" ||
    Object.keys(value).join() !== "pin" ||
    !("pin" in value) ||
    typeof value.pin !== "string" ||
    !["fixture:replay/test@1", "fixture:replay/test@2"].includes(value.pin)
  ) {
    throw new Error("the replay fixture reader requires its recorded pin alone");
  }
}

describe("replay, on the replay fixture", () => {
  replay("contracts-test-replay", readReplayFixture);

  test("refuses an array-valued pin through the fixture reader", () => {
    const recording = new TextEncoder().encode('{"pin":["fixture:replay/test@1"]}');
    expect(() => readReplayFixture(recording)).toThrow(
      "the replay fixture reader requires its recorded pin alone"
    );
  });
});

describe("replay", () => {
  const makeDirectory = temporaryDirectories("test-fixtures-contracts-replay");

  function runRecordings(recordings: Record<string, string>) {
    const repository = makeDirectory("recordings");
    mkdirSync(join(repository, ".git"));
    for (const [path, contents] of Object.entries(recordings)) {
      const file = join(repository, "contracts/replay/echo", path);
      mkdirSync(dirname(file), { recursive: true });
      writeFileSync(file, contents);
    }
    const file = join(repository, "replay.test.ts");
    writeFileSync(
      file,
      `import { replay } from ${JSON.stringify(join(import.meta.dir, "contracts.ts"))};
replay("echo", (recording) => {
  if (new TextDecoder().decode(recording) !== "kept\\n") throw new Error("reader refused bytes");
});
`
    );
    const report = join(repository, "replay.xml");
    const done = Bun.spawnSync(
      [process.execPath, "test", file, "--reporter=junit", `--reporter-outfile=${report}`],
      { cwd: repository, env: process.env }
    );
    return {
      output: `${done.stdout.toString()}${done.stderr.toString()}`,
      exitCode: done.exitCode,
      report: readFileSync(report, "utf8"),
    };
  }

  test("runs every version and file without adding or changing bytes", () => {
    const { output, exitCode, report } = runRecordings({
      "first/a.txt": "kept\n",
      "first/b.txt": "kept\n",
      "second/a.txt": "kept\n",
    });
    expect(exitCode).toBe(0);
    for (const path of ["first/a.txt", "first/b.txt", "second/a.txt"]) {
      // JUnit retains passing row names even when console output shows failures alone.
      expect(report).toContain(path);
    }
    expect(output).toContain("3 pass");
  }, 60_000);

  test("fails a reader's refused recording, naming its version and file", () => {
    const { output, exitCode, report } = runRecordings({
      "first/answer.txt": "kept\n",
      "second/refused.txt": "refused\n",
    });
    expect(exitCode).not.toBe(0);
    expect(output).toContain("1 pass");
    expect(report).toContain("first/answer.txt");
    expect(output).toContain("(fail) contracts/replay/echo > second/refused.txt");
    expect(output).toContain("contracts/replay/echo/second/refused.txt: reader refused bytes");
  }, 60_000);

  test("fails an id with no recordings, naming it", () => {
    const { output, exitCode } = runRecordings({});
    expect(exitCode).not.toBe(0);
    expect(output).toContain("contracts/replay/echo");
    expect(output).toContain("no recordings");
  }, 60_000);
});
