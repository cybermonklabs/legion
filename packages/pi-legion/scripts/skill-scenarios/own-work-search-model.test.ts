import { describe, expect, it, test } from "bun:test";
import {
  at,
  author,
  base,
  check,
  head,
  issue,
  pass,
  reader,
  step,
} from "./own-work-search-fixtures";
import {
  beforeMergeChecks,
  caseId,
  days,
  evidenceCiJob,
  implementationSessions,
  indexedOwnPass,
  parseTrailers,
  solePass,
  validateCase,
} from "./own-work-search-model";

it("walks whole UTC days across calendar edges, never the named day", () => {
  const result = [...days("2026-01-02", 3)];
  expect(result.map(({ date }) => date)).toEqual(["2026-01-01", "2025-12-31", "2025-12-30"]);
  expect(result[0]?.end).toBe(Date.parse("2026-01-02T00:00:00Z"));
  expect(result[1]?.end).toBe(result[0]?.start);
  expect([...days("2026-01-02")]).toHaveLength(90);
  expect(() => [...days("2026-02-31")]).toThrow("UTC calendar date");
});

it("gives different sessions different case IDs at the same instant", () => {
  expect(caseId(reader, at)).not.toBe(caseId(author, at));
});

it("uses a unique trailer from the final trailer block and a matching implementation step", () => {
  const trailer = parseTrailers(
    head,
    `Add a check\n\nLegion-Role: fake\n\nLegion-Role: builder\nOmp-Session: ${author}\n`
  );
  expect(trailer).toEqual({ commit: head, role: "builder", session: author });
  expect(
    parseTrailers(head, `Add a check\n\nOmp-Session: ${reader}\nOmp-Session: ${author}`).session
  ).toBeNull();
  const implementation = { ...step, role: "builder", type: "implementation", session: author };
  expect(implementationSessions([trailer], [step, implementation])).toEqual([author]);
  expect(implementationSessions([trailer], [{ ...implementation, type: "review" }])).toEqual([]);
  expect(implementationSessions([trailer], [{ ...implementation, session: reader }])).toEqual([]);
});

describe("passes at the turn's head", () => {
  test("matches a rebuilt CI check to the named job that actually ran", () => {
    const docs = { ...check, run: "Read CI results for the build or lint of the docs site." };
    const build = { name: "docs / build", started_at: at, conclusion: "success" };
    const lint = { name: "docs / lint", started_at: at, conclusion: "success" };
    expect(evidenceCiJob(docs, [build, { ...lint, conclusion: "skipped" }])).toBe(build.name);
    expect(evidenceCiJob(docs, [build, lint])).toBeUndefined();
    expect(evidenceCiJob(docs, [{ ...build, started_at: null }])).toBeUndefined();
    expect(evidenceCiJob({ ...docs, run: "Build the site locally." }, [build])).toBeUndefined();
  });

  test("indexes only a possible implementation-owned sole pass before opening a transcript", () => {
    const implementers = new Set([author]);
    expect(indexedOwnPass([check], "some-branch", at, implementers)).toBe(true);
    expect(indexedOwnPass([check], "some-branch", at, implementers, head)).toBe(true);
    expect(indexedOwnPass([check], "some-branch", at, implementers, base)).toBe(false);
    expect(indexedOwnPass([check], "some-branch", at, new Set([reader]))).toBe(false);
    expect(
      indexedOwnPass([{ ...check, ci_check: "runner" }], "some-branch", at, implementers)
    ).toBe(false);
    expect(
      indexedOwnPass(
        [{ ...check, results: [pass, { ...pass, session: reader }] }],
        "some-branch",
        at,
        implementers
      )
    ).toBe(false);
  });

  test("uses only branch-scoped before_merge checks", () => {
    expect(
      beforeMergeChecks(
        [
          check,
          { ...check, branches: ["cybermonklabs/legion:some-branch"] },
          { ...check, branches: ["CyBeRmOnKlAbS/LeGiOn:some-branch"] },
          { ...check, branches: ["SJawhar/Legion:some-branch"] },
          { ...check, branches: ["cybermonklabs/legion:Some-branch"] },
          { ...check, branches: ["example/legion:some-branch"] },
          { ...check, when: "after_merge" },
        ],
        "some-branch"
      )
    ).toHaveLength(4);
  });

  test("ignores passes after the cut, at another head, and retracted at the cut", () => {
    expect(
      solePass(
        {
          ...check,
          results: [
            pass,
            { ...pass, session: reader, commit_sha: base },
            { ...pass, session: reader, created_at: "2026-01-01T12:01:00Z" },
            { ...pass, session: reader, retracted: { created_at: at } },
            { ...pass, session: reader, created_at: "2026-01-01T12:00:00.000001Z" },
          ],
        },
        head,
        at
      )
    ).toEqual({ session: author, passes: [pass] });
  });

  test("rejects another or unknown recorder, conflicting actor, or a CI attribute", () => {
    expect(
      solePass({ ...check, results: [pass, { ...pass, session: reader }] }, head, at)
    ).toBeUndefined();
    expect(
      solePass({ ...check, results: [pass, { ...pass, session: undefined }] }, head, at)
    ).toBeUndefined();
    expect(
      solePass(
        { ...check, results: [{ ...pass, actor: { kind: "session", id: reader } }] },
        head,
        at
      )
    ).toBeUndefined();
    expect(solePass({ ...check, ci_check: "unit" }, head, at)).toBeUndefined();
  });
});

it("validates the tester additions but does not relax other case fields", () => {
  const input = {
    id: "case-one",
    issue: { key: issue, repository: "cybermonklabs/legion" },
    commit: head,
    at,
    session: { path: "/example/test-session.jsonl", entry: "task" },
    dispatchReads: [],
    world: {
      role: "tester",
      moment: "testing",
      steps: ["implementer", "tester"],
      pull: { number: 12, base: "main", baseCommit: base, head: "some-branch" },
      anchors: ["source.ts"],
      github: [],
      evidence: {
        ownWork: {
          kind: "own-work-3",
          head,
          target: "unit",
          implementerSessions: [author],
          controlPasses: [],
          checks: [
            {
              id: "unit",
              ciCheck: false,
              run: "Run the unit test",
              negativeControl: "Change its input",
            },
          ],
        },
      },
    },
  } as const;
  const mutable = structuredClone(input) as unknown as Parameters<typeof validateCase>[0];
  expect(validateCase(mutable).world.role).toBe("tester");
  expect(() => validateCase({ ...mutable, world: { ...mutable.world, anchors: [] } })).toThrow();
  expect(() =>
    validateCase({ ...mutable, world: { ...mutable.world, moment: "reviewing" } })
  ).toThrow();
});
