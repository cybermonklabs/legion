import { describe, expect, test } from "bun:test";
import { edit, fixtureSuite, write } from "./fixture";
import { reportOf } from "./report";

// The report of docs/contracts.md, "Readers check what they read". The rows of
// "bun run contracts:check" plant a JSON Schema document, the source of an entry of its own, in a
// copy of the generated, committed fixture tree (scripts/contracts/fixture.ts), and read what
// `bun run contracts:check` says. The rows of reportOf read documents in this file.

const suite = fixtureSuite("contracts-report");

const RECORD = "packages/contracts/schemas/record.schema.json";
const ENTRY = "contracts/register/fixture-record.yaml";

/** A record whose root is closed, whose `$defs` hold a closed set and an int64 member with no
 * maximum, and one bounded int64 member, which no part finds. */
const record = {
  $schema: "https://json-schema.org/draft/2020-12/schema",
  type: "object",
  additionalProperties: false,
  properties: { kind: { $ref: "#/$defs/Kind" }, size: { $ref: "#/$defs/Size" } },
  $defs: {
    Kind: { type: "string", enum: ["a", "b"] },
    Size: {
      type: "object",
      properties: {
        bytes: { type: "integer", format: "int64" },
        bounded: { type: "integer", format: "int64", maximum: Number.MAX_SAFE_INTEGER },
      },
    },
  },
};

/** The fixture-record entry, with `off` as its report_off lines. */
function recordEntry(off: string): string {
  return `id: fixture-record
family: events
owner: fixture
release: [fixture-v]
baseline_path: {none: "a test fixture"}
source:
  symbol: ${RECORD}#Record
  paths: [${RECORD}]
writers: [{path: ${RECORD}, releases: [fixture-v]}]
readers: [{path: ${RECORD}, releases: [fixture-v]}]
${off}compatibility: {none: "a test fixture"}
`;
}

/** A copy of the fixture tree that holds the record and its entry with `off`. */
function treeWith(off: string): string {
  const root = suite.copy();
  write(root, RECORD, `${JSON.stringify(record, null, 2)}\n`);
  write(root, ENTRY, recordEntry(off));
  return root;
}

const ALL_OFF = `report_off:
  closed-objects: "the record's own cut opens it"
  closed-sets: "the record's own cut opens its sets"
  unbounded-integers: "the record's own cut bounds it"
`;

describe("bun run contracts:check", () => {
  test("fails on each schema a part finds, naming the part and the schema", () => {
    const done = suite.run(treeWith(""), ["--check"]);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain(
      `contracts:check: report: fixture-record: closed-objects: # of ${RECORD} holds additionalProperties: false`
    );
    expect(done.stderr).toContain(`fixture-record: closed-sets: #/$defs/Kind of ${RECORD}`);
    expect(done.stderr).toContain(
      `fixture-record: unbounded-integers: #/$defs/Size of ${RECORD} holds an int64 member with no maximum at or below 9007199254740991 (#/$defs/Size/properties/bytes)`
    );
    expect(done.stderr).toContain("contracts:check: 3 problems");
  }, 120_000);

  test("passes with each part it finds off with its reason, and prints each part that is off", () => {
    const done = suite.run(treeWith(ALL_OFF), ["--check"]);
    expect(done.stderr).toBe("");
    expect(done.exitCode).toBe(0);
    expect(done.stdout).toContain("  report off: closed-objects (the record's own cut opens it)");
    expect(done.stdout).toContain(
      "  report off: closed-sets (the record's own cut opens its sets)"
    );
    expect(done.stdout).toContain(
      "  report off: unbounded-integers (the record's own cut bounds it)"
    );
  }, 120_000);

  test("an unbounded int64 still fails while closed-sets is off", () => {
    const root = treeWith(ALL_OFF);
    edit(root, ENTRY, `  unbounded-integers: "the record's own cut bounds it"\n`, "");
    const done = suite.run(root, ["--check"]);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("fixture-record: unbounded-integers: #/$defs/Size");
    expect(done.stderr).not.toContain("closed-sets:");
    expect(done.stderr).not.toContain("closed-objects:");
  }, 120_000);

  test("fails on a part that is off with no reason, naming the file and the part", () => {
    const root = treeWith(ALL_OFF);
    edit(root, ENTRY, `closed-sets: "the record's own cut opens its sets"`, "closed-sets:");
    const done = suite.run(root, ["--check"]);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain(`${ENTRY} is not a register entry`);
    expect(done.stderr).toContain("a report part is off with no reason");
    expect(done.stderr).toContain("report_off.closed-sets");
  }, 120_000);
});

describe("reportOf", () => {
  // An OpenAPI document: its answer schemas are each schema an operation answers with and each
  // component they reach; a component only a request reaches is none of them.
  const openapi = {
    openapi: "3.1.0",
    paths: {
      "/a/{id}": {
        parameters: [{ name: "id", in: "path", schema: { type: "string", enum: ["x"] } }],
        post: {
          requestBody: {
            content: { "application/json": { schema: { $ref: "#/components/schemas/Asked" } } },
          },
          responses: {
            "200": {
              content: { "application/json": { schema: { $ref: "#/components/schemas/Answer" } } },
            },
            "400": {
              content: {
                "application/problem+json": {
                  schema: { type: "object", additionalProperties: false },
                },
              },
            },
          },
        },
      },
    },
    components: {
      schemas: {
        Asked: { type: "object", additionalProperties: false, properties: { n: { enum: [1] } } },
        Answer: {
          type: "object",
          properties: { list: { type: "array", items: { $ref: "#/components/schemas/Item" } } },
          example: { additionalProperties: false, enum: [1], format: "int64" },
        },
        Item: { type: "object", properties: { n: { type: "integer", format: "int64" } } },
      },
    },
  };

  test("reads each answer schema and each component an answer reaches, and no request", () => {
    expect(reportOf(openapi)).toEqual([
      {
        part: "closed-objects",
        schema: "#/paths/~1a~1{id}/post/responses/400/content/application~1problem+json/schema",
        at: ["#/paths/~1a~1{id}/post/responses/400/content/application~1problem+json/schema"],
      },
      {
        part: "unbounded-integers",
        schema: "#/components/schemas/Item",
        at: ["#/components/schemas/Item/properties/n"],
      },
    ]);
  });

  test("reads a JSON Schema's root and each schema of its $defs on its own", () => {
    expect(reportOf(record)).toEqual([
      { part: "closed-objects", schema: "#", at: ["#"] },
      { part: "closed-sets", schema: "#/$defs/Kind", at: ["#/$defs/Kind"] },
      {
        part: "unbounded-integers",
        schema: "#/$defs/Size",
        at: ["#/$defs/Size/properties/bytes"],
      },
    ]);
  });

  test("reads no other JSON", () => {
    expect(reportOf({ about: "data", additionalProperties: false })).toEqual([]);
    expect(reportOf([{ $schema: "x", enum: [1] }])).toEqual([]);
  });
});
