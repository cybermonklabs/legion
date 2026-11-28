import { afterEach, describe, expect, test } from "bun:test";
import { mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { readFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { GraphEdge, GraphNode } from "../../../packages/contracts/src/dispatch-api";
import type { CensusReport } from "../check-runs-census.ts";
// A namespace read, so that a build lacking one export fails the rows that read it and no others.
import * as censusModule from "../check-runs-census.ts";

const script = join(import.meta.dir, "..", "check-runs-census.ts");
const fixtures = join(import.meta.dir, "..", "__fixtures__", "check-runs-census");
const makeDirectory = temporaryDirectories("check-runs-census");
const servers: Array<{ stop: (force?: boolean) => void }> = [];

afterEach(() => {
  for (const server of servers.splice(0)) server.stop(true);
});

/** Each row spawns the census, and several plant a checkout: git and a Bun process on a loaded
 *  box take longer than `bun:test`'s own five seconds. */
const SLOW = 120_000;

function fixture(name: string): string {
  return readFileSync(join(fixtures, name), "utf8");
}

/** One document of a stand-in issue: what its documents list names and what its text read answers. */
interface StubDocument {
  readonly slug: string;
  readonly role: string;
  readonly markdown?: string;
}

interface StubIssue {
  readonly status: string;
  readonly documents: StubDocument[];
}

/** The reference the Verification document names as the source of the first list. */
const REFERENCED_BY = "dispatch://INFRA-1196/comment/c0b271c7-fd09-485f-8787-862d45795160";

const CLEAN = fixture("clean-verification.md");

/** How many `todo` issues the stand-in lists: more than one page of the listing's largest page
 *  (250), so a whole run must read a second page. Rows 55 and 300 hold a planted p1. */
const TODO_ISSUES = 300;

/**
 * Every issue of the stand-in project, and the documents each holds. The named issues are the
 * Verification document's own controls; `INFRA-9001` to `INFRA-9300` are the `todo` listing.
 * `unreadable` adds the issue whose named Verification document does not load.
 */
function textsIssues(options: { unreadable?: boolean } = {}): Record<string, StubIssue> {
  const verification = (markdown: string): StubDocument[] => [
    { slug: "spec", role: "" },
    { slug: "verification-md", role: "verification", markdown },
  ];
  const issues: Record<string, StubIssue> = {
    "INFRA-3903": { status: "in_progress", documents: verification(CLEAN) },
    "INFRA-1588": {
      status: "in_progress",
      documents: verification(fixture("owner-rule-own-check.md")),
    },
    "INFRA-3937": {
      status: "in_progress",
      documents: verification(fixture("old-rule-item-2.md")),
    },
    "INFRA-3940": {
      status: "in_progress",
      documents: verification(fixture("old-rule-item-4.md")),
    },
    "INFRA-1152": {
      status: "in_progress",
      documents: [
        ...verification(CLEAN),
        { slug: "plan-md", role: "plan", markdown: fixture("plan-p3.md") },
      ],
    },
    // Its documents list names only its spec, so it counts as read with no checks.
    "INFRA-4538": { status: "in_progress", documents: [{ slug: "spec", role: "" }] },
    "INFRA-3945": {
      status: "done",
      documents: verification(fixture("p1-bold-line-break.md")),
    },
    "INFRA-3939": {
      status: "retro",
      documents: verification(fixture("p1-bold-line-break.md")),
    },
  };
  if (options.unreadable === true) {
    issues["INFRA-1276"] = {
      status: "in_progress",
      documents: [
        { slug: "spec", role: "" },
        { slug: "verification-md", role: "verification" },
      ],
    };
  }
  for (let index = 1; index <= TODO_ISSUES; index++) {
    const planted = index === 55 || index === TODO_ISSUES;
    issues[`INFRA-${9000 + index}`] = {
      status: "todo",
      documents: verification(planted ? fixture("p1-bold-line-break.md") : CLEAN),
    };
  }
  return issues;
}

/** A graph node as the references route answers it, with the facts every node carries. */
function node(named: Pick<GraphNode, "kind" | "id"> & Partial<GraphNode>): GraphNode {
  return {
    made_by: [],
    made_at: null,
    changed_by: [],
    changed_at: null,
    parent: null,
    parent_version: null,
    ...named,
  };
}

function edge(target: GraphNode): GraphEdge {
  return {
    kind: "mentions",
    created_at: "2026-11-20T10:00:00.000Z",
    direction: "in",
    node: target,
    source_seq: null,
  };
}

function artifactEdge(issue: string, slug: string): GraphEdge {
  return edge(
    node({
      kind: "artifact",
      id: `artifact-${issue}-${slug}`,
      issue_key: issue,
      ref: `dispatch://${issue}/artifact/${slug}`,
    })
  );
}

/** The documents the first list names, as `GET /api/v1/references` answers them: an artifact node
 *  for each, and one block node, whose row is its document. */
function referencedEdges(): GraphEdge[] {
  const issues = [
    "INFRA-3903",
    "INFRA-1588",
    "INFRA-3937",
    "INFRA-3940",
    "INFRA-3945",
    "INFRA-3939",
  ];
  return [
    ...issues.map((issue) => artifactEdge(issue, "verification-md")),
    edge(
      node({
        kind: "block",
        id: "dispatch://INFRA-1152/artifact/verification-md#b-one",
        block_id: "b-one",
        issue_key: "INFRA-1152",
        document: "dispatch://INFRA-1152/artifact/verification-md",
      })
    ),
  ];
}

/** What a text control changes in the stand-in's answers. */
interface TextsStub {
  /** The references the first list answers, in place of `referencedEdges()`. */
  readonly edges?: GraphEdge[];
  /** The `todo` listing answers page one's first 50 keys again for its second page. */
  readonly repeatSecondPage?: boolean;
  /** The `todo` listing answers 500 for its second page. */
  readonly failSecondPage?: boolean;
}

/** A stand-in Dispatch for the text census: the first list's references, the project's issues by
 *  status with their totals, each issue's documents list, and each document's text. */
function stubTexts(issues: Record<string, StubIssue>, options: TextsStub = {}): string {
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      const path = url.pathname;
      if (path === "/api/v1/references") {
        if (url.searchParams.get("to") !== REFERENCED_BY) return Response.json({ edges: [] });
        return Response.json({
          node: { kind: "comment", id: "c0b271c7" },
          edges: options.edges ?? referencedEdges(),
        });
      }
      if (path === "/api/v1/issues") {
        const status = url.searchParams.get("status");
        const keys = Object.keys(issues)
          .filter((key) => status === null || issues[key]?.status === status)
          .sort();
        const limit = Number(url.searchParams.get("limit") ?? "0");
        const offset = Number(url.searchParams.get("offset") ?? "0");
        if (limit === 0) return Response.json(keys.map((key) => ({ key })));
        if (status === "todo" && offset > 0 && options.failSecondPage === true) {
          return new Response("listing unavailable", { status: 500 });
        }
        const page =
          status === "todo" && offset > 0 && options.repeatSecondPage === true
            ? keys.slice(0, 50)
            : keys.slice(offset, offset + limit);
        return Response.json({
          issues: page.map((key) => ({ key })),
          total: keys.length,
          limit,
          offset,
        });
      }
      const read = path.match(/^\/api\/v1\/issues\/([^/]+)$/);
      if (read) {
        const issue = issues[read[1] ?? ""];
        if (issue === undefined) return new Response("no issue", { status: 404 });
        return Response.json({
          key: read[1],
          status: issue.status,
          artifacts: issue.documents.map((document) => ({
            id: `artifact-${read[1]}-${document.slug}`,
            slug: document.slug,
            role: document.role,
            name: document.slug,
          })),
        });
      }
      const text = path.match(/^\/api\/v1\/issues\/([^/]+)\/artifacts\/([^/]+)\/text$/);
      if (text) {
        const document = issues[text[1] ?? ""]?.documents.find((row) => row.slug === text[2]);
        if (document?.markdown === undefined) {
          return Response.json({ code: "NOT_FOUND", error: "no such version" }, { status: 404 });
        }
        return Response.json({ markdown: document.markdown, token: "sha256:fixture", version: 3 });
      }
      return new Response("not found", { status: 404 });
    },
  });
  servers.push(server);
  return `http://127.0.0.1:${server.port}`;
}

async function runCensus(
  args: readonly string[],
  environment: Record<string, string>
): Promise<{ stdout: string; stderr: string; exitCode: number }> {
  // DISPATCH_TOKEN_FILE outranks DISPATCH_TOKEN, so a pane's own token file would reach the stub.
  const { DISPATCH_TOKEN_FILE: _paneTokenFile, ...inherited } = process.env;
  const census = Bun.spawn(["bun", script, ...args], {
    env: { ...inherited, ...environment },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, exitCode] = await Promise.all([
    new Response(census.stdout).text(),
    new Response(census.stderr).text(),
    census.exited,
  ]);
  return { stdout, stderr, exitCode };
}

async function census(
  args: readonly string[],
  url: string
): Promise<{ report: CensusReport; exitCode: number; stderr: string }> {
  const run = await runCensus([...args, "--json"], {
    DISPATCH_URL: url,
    DISPATCH_TOKEN: "token",
  });
  if (!run.stdout.startsWith("{")) {
    throw new Error(`census printed no report: ${run.stdout}\n${run.stderr}`);
  }
  return {
    report: JSON.parse(run.stdout) as CensusReport,
    exitCode: run.exitCode,
    stderr: run.stderr,
  };
}

/** Each listed row as `<issue> <document> <rules>`, which is what every control names. */
function listed(report: CensusReport): string[] {
  return report.rows.map(
    (row) => `${row.issue} ${row.document ?? ""} ${(row.rules ?? []).join("+")}`
  );
}

const TEXTS = ["texts", "--project", "INFRA", "--referenced-by", REFERENCED_BY];

describe("the text census", () => {
  test(
    "it lists each old sentence of the two sources and stays quiet on an owner's own rule",
    async () => {
      const { report, exitCode } = await census(TEXTS, stubTexts(textsIssues()));

      expect(report.unknown).toEqual([]);
      expect(report.complete).toBe(true);
      // Row 55 is on the first page; row 300 is on the second page of 250.
      expect(listed(report)).toContain("INFRA-9055 verification-md p1");
      expect(listed(report)).toContain("INFRA-9300 verification-md p1");
      // The first list's documents: item 2 by the CI-recording pattern, item 4 by the old-rule one.
      expect(listed(report)).toContain("INFRA-3937 verification-md old-rule+ci-recording");
      expect(listed(report)).toContain("INFRA-3940 verification-md old-rule");
      // The plan of an issue of the first list is read beside its Verification document.
      expect(listed(report)).toContain("INFRA-1152 plan-md p3");
      // An owner's narrower rule for its own check, and the two texts that hold the new words.
      expect(listed(report).join("\n")).not.toContain("INFRA-1588");
      expect(listed(report).join("\n")).not.toContain("INFRA-3903");
      expect(listed(report).join("\n")).not.toContain("INFRA-4538");
      // Every issue whose documents list the census read, the two whose texts it then left for
      // being done or in `retro` among them.
      expect(report.read?.issues).toBe(TODO_ISSUES + 8);
      expect(report.read?.texts).toBe(TODO_ISSUES + 6);
      expect(report.notRead?.map((row) => `${row.issue} ${row.reason}`)).toEqual([
        "INFRA-3939 retro",
        "INFRA-3945 done",
      ]);
      expect(exitCode).toBe(1);

      const row = report.rows.find((listing) => listing.issue === "INFRA-9055");
      expect(row?.version).toBe(3);
      expect(row?.token).toBe("sha256:fixture");
      expect(row?.match).toBe("The tester repeats no check");
      expect(row?.paragraph).toContain(
        "The implementer records each `before_merge` check with no `ci_check` at the head it hands off."
      );
    },
    SLOW
  );

  test(
    "a run whose patterns match nothing misses the two planted items, and reports the break",
    async () => {
      const { report, exitCode } = await census(
        [...TEXTS, "--break-patterns"],
        stubTexts(textsIssues())
      );
      expect(listed(report)).toContain("INFRA-9055 verification-md p1");
      expect(listed(report).join("\n")).not.toContain("INFRA-3937");
      expect(listed(report).join("\n")).not.toContain("INFRA-3940");
      expect(exitCode).toBe(1);
    },
    SLOW
  );

  test(
    "a second document the first list names on one issue is read beside the first",
    async () => {
      const issues = textsIssues();
      issues["INFRA-3903"]?.documents.push({
        slug: "extra-md",
        role: "",
        markdown: fixture("p1-bold-line-break.md"),
      });
      const edges = [...referencedEdges(), artifactEdge("INFRA-3903", "extra-md")];
      const { report, exitCode } = await census(TEXTS, stubTexts(issues, { edges }));
      expect(listed(report)).toContain("INFRA-3903 extra-md p1");
      expect(report.unknown).toEqual([]);
      expect(exitCode).toBe(1);
    },
    SLOW
  );

  test(
    "a first list whose edges name no document reports UNKNOWN",
    async () => {
      const comment = edge(node({ kind: "comment", id: "comment-1", issue_key: "INFRA-3903" }));
      const { report, exitCode } = await census(
        TEXTS,
        stubTexts(textsIssues(), { edges: [comment] })
      );
      expect(report.unknown.map((row) => row.reason).join("\n")).toContain("named no document");
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  test(
    "a text that does not load reports UNKNOWN",
    async () => {
      const { report, exitCode } = await census(
        TEXTS,
        stubTexts(textsIssues({ unreadable: true }))
      );
      expect(report.unknown.map((row) => `${row.issue} ${row.what}`)).toContain(
        "INFRA-1276 verification-md"
      );
      expect(report.complete).toBe(false);
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  test(
    "one page of 50 for each status reports UNKNOWN, because its count is below the total",
    async () => {
      const { report, exitCode } = await census(
        [...TEXTS, "--limit", "50"],
        stubTexts(textsIssues())
      );
      expect(report.unknown.map((row) => row.reason).join("\n")).toContain(`50 of ${TODO_ISSUES}`);
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  test(
    "a second page that repeats issues of the first reports UNKNOWN",
    async () => {
      const { report, exitCode } = await census(
        TEXTS,
        stubTexts(textsIssues(), { repeatSecondPage: true })
      );
      const reasons = report.unknown.map((row) => row.reason).join("\n");
      expect(reasons).toContain(`250 of ${TODO_ISSUES}`);
      expect(reasons).toContain("repeated");
      expect(listed(report).join("\n")).not.toContain("INFRA-9300");
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  test(
    "a page that does not load reports UNKNOWN, and keeps what the run found",
    async () => {
      const { report, exitCode } = await census(
        TEXTS,
        stubTexts(textsIssues(), { failSecondPage: true })
      );
      expect(report.unknown.map((row) => `${row.what} ${row.reason}`).join("\n")).toContain("todo");
      expect(listed(report)).toContain("INFRA-3937 verification-md old-rule+ci-recording");
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  test(
    "a listed issue is read whether it is done or not, and a run with nothing to list exits 0",
    async () => {
      const url = stubTexts(textsIssues());
      const keys = join(makeDirectory(), "keys.txt");
      writeFileSync(keys, "INFRA-3945\n");
      const done = await census(["texts", "--project", "INFRA", "--keys", keys], url);
      expect(listed(done.report)).toEqual(["INFRA-3945 verification-md p1"]);
      expect(done.exitCode).toBe(1);

      writeFileSync(keys, "INFRA-3903\n");
      const quiet = await census(["texts", "--project", "INFRA", "--keys", keys], url);
      expect(quiet.report.rows).toEqual([]);
      expect(quiet.report.unknown).toEqual([]);
      expect(quiet.exitCode).toBe(0);
    },
    SLOW
  );
});

describe("the owner's narrower rule", () => {
  const ownChecks = new Set(["c13"]);
  const rulesOf = (sentence: string, own: ReadonlySet<string> = ownChecks): string[] =>
    censusModule
      .matchesIn(sentence, own, censusModule.DEFAULT_PATTERNS)
      .flatMap((found) => found.rules);

  test("a rule on every check is listed", () => {
    expect(rulesOf("The tester does not run any before_merge check again.")).toEqual(["old-rule"]);
  });

  test("a rule restricted to the document's own check stays quiet", () => {
    expect(rulesOf("The tester does not run c13 again: the implementer owns it.")).toEqual([]);
  });

  test("a rule on every check that names an own check as an example is listed", () => {
    expect(rulesOf("The tester does not run any before_merge check again, including c13.")).toEqual(
      ["old-rule"]
    );
  });

  // A rule whose subject is any check, with an own check only as an example, is a class rule.
  for (const sentence of [
    "The tester does not run a before_merge check again, including c13.",
    "The tester does not run each check again, such as c13.",
    "The tester does not run before_merge checks again, c13 among them.",
    "The tester does not run a check again, for example c13.",
    "The tester does not run them all again, c13 too.",
  ]) {
    test(`a class rule that names an own check is listed: ${sentence}`, () => {
      expect(rulesOf(sentence)).toEqual(["old-rule"]);
    });
  }

  test("a rule that names two own checks is listed", () => {
    expect(rulesOf("The tester does not run c13 or c14 again.", new Set(["c13", "c14"]))).toEqual([
      "old-rule",
    ]);
  });

  for (const sentence of [
    "The tester does not run check c13 again: the implementer owns it.",
    "The tester does not run the c13 check again.",
  ]) {
    test(`a rule on the one own check, by its own noun, stays quiet: ${sentence}`, () => {
      expect(rulesOf(sentence)).toEqual([]);
    });
  }

  // A rule is exempt only where the named check is what its verb acts on, and nothing after that
  // clause can add to what it covers.
  for (const sentence of [
    "The tester does not run anything again, c13 included.",
    "The tester does not run anything again.",
    "The tester does not run c13 again, nor anything else.",
    "The tester does not run c13 again, or the lint of the page.",
    "The tester does not run c13 again, and it repeats no other run.",
  ]) {
    test(`a rule whose verb acts on more than the one own check is listed: ${sentence}`, () => {
      expect(rulesOf(sentence)).toEqual(["old-rule"]);
    });
  }

  for (const sentence of [
    "The tester does not run c13 again.",
    "`c13` runs once at the head, by the implementer.",
    "The tester does not run c13 again: it spends production's chat model.",
  ]) {
    test(`a rule whose verb acts on the one own check alone stays quiet: ${sentence}`, () => {
      expect(rulesOf(sentence)).toEqual([]);
    });
  }
});

/** The planted round, as `round.json` holds it, with the changes each control makes. */
interface RoundScene {
  readonly issue: string;
  readonly since: string;
  readonly status: string;
  readonly events: readonly Record<string, unknown>[];
  readonly handoffs: readonly Record<string, unknown>[];
  readonly checks: Record<string, unknown>[];
  readonly outputs: Record<string, string>;
  /** Outputs the stand-in answers with a redirect, by name, to the location given. */
  readonly redirects?: Record<string, string>;
  /** The issue's plan, where the round has one. */
  readonly plan?: string;
}

function roundScene(): RoundScene {
  return JSON.parse(fixture("round.json")) as RoundScene;
}

/** One result of the round's session on `c3` at `H1`, as the controls change it. */
function c3Result(options: {
  session?: string;
  output?: string;
  observed?: string;
}): Record<string, unknown> {
  const session = options.session ?? "ses-tester";
  return {
    id: "c3-round",
    session,
    actor: { kind: "session", id: session, proven: true },
    role: "tester",
    verdict: "pass",
    commit_sha: "H1",
    created_at: "2026-11-24T10:14:00Z",
    run: `bun test fixtures/c3.test.ts (output {stub}/outputs/${options.output ?? "c3-H1.txt"})`,
    observed: options.observed ?? "1 pass.",
  };
}

/** The retraction a result carries once its session took it back. */
const RETRACTION = {
  reason: "The run was wrong.",
  actor: { kind: "session", id: "ses-tester" },
  created_at: "2026-11-24T10:20:00Z",
};

/** A second server, neither GitHub nor the stand-in Dispatch, that answers c3's output at `H1`
 *  under `/outputs/c3-H1.txt` and counts the requests it answers. */
function outputHost(): { origin: string; host: string; requests: () => number } {
  let requests = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch() {
      requests += 1;
      return new Response("$ bun test fixtures/c3.test.ts\nat H1\n 1 pass\n");
    },
  });
  servers.push(server);
  return {
    origin: `http://127.0.0.1:${server.port}`,
    host: `127.0.0.1:${server.port}`,
    requests: () => requests,
  };
}

function withResult(scene: RoundScene, check: string, result: Record<string, unknown>): RoundScene {
  const checks = scene.checks.map((block) =>
    block.block_id === check
      ? { ...block, results: [...(block.results as unknown[]), result] }
      : block
  );
  return { ...scene, checks };
}

function withC3(scene: RoundScene, result: Record<string, unknown>): RoundScene {
  return withResult(scene, "c3", result);
}

/** One result of a round's session on a check, for the second round's reads. */
function passAt(check: string, head: string, at: string): Record<string, unknown> {
  return {
    id: `${check}-${head}`,
    session: "ses-tester",
    actor: { kind: "session", id: "ses-tester", proven: true },
    role: "tester",
    verdict: "pass",
    commit_sha: head,
    created_at: at,
    run: `bun test fixtures/${check}.test.ts (output {stub}/outputs/${check}-${head}.txt)`,
    observed: "1 pass.",
  };
}

/**
 * A second round of the same issue: another move into testing, a second `test` handoff at `H2`,
 * and the runs of that round. The pass of `c3` at `H1` falls inside the first round's window, so
 * the first round holds a run of every check. The second round's `c3` pass is at its own head
 * but was recorded before the move that started it, so that round holds none.
 */
function withSecondRound(scene: RoundScene): RoundScene {
  const checks = scene.checks.map((check) => {
    const id = check.block_id;
    if (id !== "c1" && id !== "c2" && id !== "c3") return check;
    const added =
      id === "c3"
        ? [c3Result({}), passAt("c3", "H2", "2026-11-24T11:30:00Z")]
        : [passAt(String(id), "H2", id === "c1" ? "2026-11-24T12:10:00Z" : "2026-11-24T12:12:00Z")];
    return { ...check, results: [...(check.results as unknown[]), ...added] };
  });
  return {
    ...scene,
    events: [
      ...scene.events,
      {
        id: 5,
        seq: 5,
        type: "issue.updated",
        created_at: "2026-11-24T12:00:00Z",
        payload: { status: "testing", changed: ["status"] },
      },
    ],
    handoffs: [
      ...scene.handoffs,
      {
        id: "handoff-test-2",
        phase: "test",
        version: 2,
        author: { kind: "session", id: "ses-tester" },
        created_at: "2026-11-24T12:50:00Z",
        body: '{"head":"H2","note":"Walked the page at H2."}',
      },
    ],
    checks,
    outputs: {
      ...scene.outputs,
      "c1-H2.txt": "$ bun test fixtures/c1.test.ts\nat H2\n 1 pass\n",
      "c2-H2.txt": "$ bun test fixtures/c2.test.ts\nat H2\n 1 pass\n",
    },
  };
}

function stubRounds(
  scene: RoundScene,
  options: { loseOutput?: boolean; failListing?: boolean } = {}
): string {
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      const path = url.pathname;
      const origin = `http://127.0.0.1:${server.port}`;
      const fill = (value: string): string => value.replaceAll("{stub}", origin);
      if (path === "/api/v1/issues") {
        if (options.failListing === true) {
          return new Response("listing unavailable", { status: 500 });
        }
        return Response.json([{ key: scene.issue }]);
      }
      if (path === `/api/v1/issues/${scene.issue}`) {
        return Response.json({
          key: scene.issue,
          status: scene.status,
          artifacts:
            scene.plan === undefined
              ? []
              : [{ id: "artifact-plan", slug: "plan-md", role: "plan", name: "plan-md" }],
        });
      }
      const planText = path.match(/^\/api\/v1\/issues\/[^/]+\/artifacts\/plan-md\/text$/);
      if (planText && scene.plan !== undefined) {
        return Response.json({ markdown: scene.plan, token: "sha256:fixture", version: 2 });
      }
      if (path === `/api/v1/issues/${scene.issue}/events`) {
        const after = Number(url.searchParams.get("after") ?? "0");
        return Response.json(scene.events.filter((event) => Number(event.seq) > after));
      }
      if (path === `/api/v1/issues/${scene.issue}/handoffs`) {
        return Response.json(
          [...scene.handoffs].reverse().map(({ body: _body, ...summary }) => summary)
        );
      }
      const handoff = path.match(/^\/api\/v1\/handoffs\/(.+)$/);
      if (handoff) {
        const found = scene.handoffs.find((row) => row.id === handoff[1]);
        if (found === undefined) return new Response("not found", { status: 404 });
        return Response.json({ issue_key: scene.issue, ...found });
      }
      if (path === `/api/v1/issues/${scene.issue}/results`) {
        return Response.json({
          issue: scene.issue,
          verification_artifact_id: "artifact-verification",
          checks: scene.checks.map((check) => ({
            ...check,
            results: (check.results as Record<string, string>[]).map((result) => ({
              ...result,
              run: fill(result.run ?? ""),
              observed: fill(result.observed ?? ""),
            })),
          })),
        });
      }
      const output = path.match(/^\/outputs\/(.+)$/);
      if (output) {
        const moved = scene.redirects?.[output[1] ?? ""];
        if (moved !== undefined) return Response.redirect(moved, 302);
        const body = scene.outputs[output[1] ?? ""];
        if (body === undefined || options.loseOutput === true) {
          return new Response("gone", { status: 404 });
        }
        return new Response(body, { headers: { "content-type": "text/plain" } });
      }
      return new Response("not found", { status: 404 });
    },
  });
  servers.push(server);
  return `http://127.0.0.1:${server.port}`;
}

function gitIn(directory: string, ...args: string[]): string {
  const run = Bun.spawnSync(["git", "-C", directory, ...args], { stdout: "pipe", stderr: "pipe" });
  if (run.exitCode !== 0) {
    throw new Error(`git ${args.join(" ")}: ${run.stderr.toString()}`);
  }
  return run.stdout.toString().trim();
}

function writeFiles(directory: string, files: Record<string, string>): void {
  for (const [path, body] of Object.entries(files)) {
    mkdirSync(join(directory, dirname(path)), { recursive: true });
    writeFileSync(join(directory, path), body);
  }
}

/** A planted checkout whose one commit `H1` holds `files`. */
function plantRepository(files: Record<string, string>): string {
  const directory = makeDirectory();
  writeFiles(directory, files);
  gitIn(directory, "init", "-q", "-b", "main");
  gitIn(directory, "config", "user.email", "census@example.invalid");
  gitIn(directory, "config", "user.name", "Census");
  gitIn(directory, "config", "commit.gpgsign", "false");
  gitIn(directory, "add", "-A");
  gitIn(directory, "commit", "-q", "-m", "plant");
  // Branches, not tags: the box signs an annotated tag, which needs a message of its own. Both
  // planted heads name the one commit, so each round's workflows are read at a commit it holds.
  gitIn(directory, "branch", "H1");
  gitIn(directory, "branch", "H2");
  return directory;
}

/** The ordinary pull request's job that proves `c5`, the check carrying `ci_check: test`. */
const CI_WORKFLOW = `name: ci
on:
  pull_request:
jobs:
  test:
    if: \${{ !github.event.pull_request.draft }}
    runs-on: ubuntu-24.04
    steps:
      - run: bun test fixtures/c5.test.ts
`;

const ROUND_REPOSITORY = { ".github/workflows/ci.yaml": CI_WORKFLOW };

/** A workflow of an ordinary pull request whose one job holds `body` under its `steps:`. */
function pullRequestJob(job: string, body: string): string {
  return `name: ${job}\non:\n  pull_request:\njobs:\n  ${job}:\n    runs-on: ubuntu-24.04\n${body}`;
}

/** c3 as the reviewer's probe of CI's proof gives it: its `ci_check` names the job `job`, `rows`
 *  by default, so only a step of a job of that name can prove it; `run`, where given, is its run. */
function c3OfRows(job = "rows", run?: string): RoundScene {
  const scene = roundScene();
  const checks = scene.checks.map((check) =>
    check.block_id === "c3"
      ? { ...check, ci_check: job, ...(run === undefined ? {} : { run }) }
      : check
  );
  return { ...scene, checks };
}

/** A workflow of an ordinary pull request: `top` holds its keys beside `on`, `jobs` its jobs. */
function pullRequestWorkflow(jobs: string, top = ""): string {
  return `name: rows\non:\n  pull_request:\n${top}jobs:\n${jobs}`;
}

/** A job `id` of a workflow, with `keys` before its `steps:`, which hold `steps`. */
function workflowJob(id: string, keys: string, steps: string): string {
  return `  ${id}:\n    runs-on: ubuntu-24.04\n${keys}    steps:\n${steps}`;
}

/** One step that runs c3's command alone. */
const C3_STEP = "      - run: bun test fixtures/c3.test.ts\n";

/** The planted workflow of the probes, and the place of its one job's one step. */
const ROWS = ".github/workflows/rows.yaml";
const ROWS_STEP = `${ROWS}, job rows, step 1`;

/** Each check the census cannot judge, as `<what> <reason>`. */
function cannotJudge(report: CensusReport): string[] {
  return report.unknown
    .map((row) => `${row.what} ${row.reason}`)
    .filter((line) => line.includes("cannot judge"));
}

async function rounds(
  scene: RoundScene,
  options: { repository?: Record<string, string>; loseOutput?: boolean } = {}
): Promise<{ report: CensusReport; exitCode: number; keys: string }> {
  const url = stubRounds(scene, { ...(options.loseOutput === true ? { loseOutput: true } : {}) });
  const repository = plantRepository({ ...ROUND_REPOSITORY, ...options.repository });
  const out = makeDirectory();
  const run = await census(
    ["rounds", "--project", "ACME", "--since", scene.since, "--repo", repository, "--out", out],
    url
  );
  return { ...run, keys: await readFile(join(out, "keys.txt"), "utf8") };
}

/** Each listed round row as `<check> <reason>`. */
function roundRows(report: CensusReport): string[] {
  return report.rows.map((row) => `${row.check ?? ""} ${row.reason ?? ""}`);
}

describe("the rounds census", () => {
  test(
    "it lists the check with no result of the round's session at the head, and nothing else",
    async () => {
      const { report, exitCode, keys } = await rounds(roundScene());
      expect(report.unknown).toEqual([]);
      expect(report.rows.map((row) => row.check)).toEqual(["c3"]);
      expect(roundRows(report)[0]).toContain("no result of the round's session at the head");
      expect(report.rows[0]?.words).toContain("The third row of the page.");
      expect(report.rows[0]?.head).toBe("H1");
      expect(report.rows[0]?.session).toBe("ses-tester");
      expect(report.rows[0]?.step).toBe("run");
      // A check whose words give its run to a person and one that is not `before_merge` are out
      // of the round; the one carrying `ci_check` is CI's, by the job its attribute names.
      expect(report.excluded?.map((row) => `${row.check} ${row.reason}`)).toEqual([
        "c4 its words give its run only to another runner",
        "c6 its when is after_merge",
      ]);
      expect(report.ci?.map((row) => `${row.check} ${row.job}`)).toEqual([
        "c5 .github/workflows/ci.yaml test",
      ]);
      // A result whose actor does not carry `proven` is named.
      expect(report.unproven).toEqual(["c2-tester"]);
      expect(keys).toBe("ACME-1\n");
      expect(exitCode).toBe(1);
    },
    SLOW
  );

  test(
    "an updated issue with no move into testing is no round, and the run reports UNKNOWN",
    async () => {
      const { report, exitCode, keys } = await rounds({ ...roundScene(), events: [] });
      expect(report.unknown.map((row) => row.reason).join("\n")).toContain("moved into testing");
      expect(report.complete).toBe(false);
      expect(keys).toBe("");
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  test(
    "a listing that does not load reports UNKNOWN in a report",
    async () => {
      const url = stubRounds(roundScene(), { failListing: true });
      const out = makeDirectory();
      const { report, exitCode } = await census(
        [
          "rounds",
          "--project",
          "ACME",
          "--since",
          roundScene().since,
          "--repo",
          plantRepository(ROUND_REPOSITORY),
          "--out",
          out,
        ],
        url
      );
      expect(report.unknown.map((row) => row.reason).join("\n")).toContain("500");
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  test(
    "a pass of the round's session at the head, with its output there, is a run",
    async () => {
      const { report, exitCode } = await rounds(withC3(roundScene(), c3Result({})));
      expect(report.rows).toEqual([]);
      expect(report.unknown).toEqual([]);
      expect(exitCode).toBe(0);
    },
    SLOW
  );

  test(
    "a retracted pass of the round's session at the head is no run, so the check is listed",
    async () => {
      const { report, exitCode } = await rounds(
        withC3(roundScene(), { ...c3Result({}), retracted: RETRACTION })
      );
      expect(report.unknown).toEqual([]);
      expect(roundRows(report)).toEqual(["c3 no result of the round's session at the head"]);
      expect(exitCode).toBe(1);
    },
    SLOW
  );

  test(
    "a pass of the check's older words is not judged: the check is left out of the round and named, and nothing is listed",
    async () => {
      const older = { ...c3Result({}), id: "c3-older", check_words_moved: true };
      const { report, exitCode } = await rounds(withC3(roundScene(), older));
      expect(report.unknown).toEqual([]);
      expect(report.rows).toEqual([]);
      expect(report.excluded).toContainEqual({
        issue: expect.any(String),
        round: expect.any(Number),
        check: "c3",
        reason:
          "its words moved after the round's session recorded its result at the head, so it is not judged",
        detail: older.id,
      });
      expect(exitCode).toBe(0);
    },
    SLOW
  );

  test(
    "a pass of the check's older words beside one at its words now is judged by the one now",
    async () => {
      const older = { ...c3Result({}), id: "c3-older", check_words_moved: true };
      const { report, exitCode } = await rounds(withC3(withC3(roundScene(), older), c3Result({})));
      expect(report.rows).toEqual([]);
      expect(report.unknown).toEqual([]);
      expect(exitCode).toBe(0);
    },
    SLOW
  );

  test(
    "a pass whose output is on a host neither GitHub nor Dispatch is not read, and reports UNKNOWN",
    async () => {
      const elsewhere = outputHost();
      const result = {
        ...c3Result({}),
        run: `bun test fixtures/c3.test.ts (output ${elsewhere.origin}/outputs/c3-H1.txt)`,
      };
      const { report, exitCode } = await rounds(withC3(roundScene(), result));
      expect(report.unknown.map((row) => `${row.what} ${row.reason}`)).toEqual([
        `c3 at H1 its output did not load: the census reads output only from GitHub and from the configured Dispatch, not from ${elsewhere.host}: ${elsewhere.origin}/outputs/c3-H1.txt`,
      ]);
      expect(elsewhere.requests()).toBe(0);
      expect(report.rows).toEqual([]);
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  test(
    "a pass whose output redirects to a host neither GitHub nor Dispatch is not read there",
    async () => {
      const elsewhere = outputHost();
      const scene = withC3(roundScene(), c3Result({ output: "c3-moved.txt" }));
      const { report, exitCode } = await rounds({
        ...scene,
        redirects: { "c3-moved.txt": `${elsewhere.origin}/outputs/c3-H1.txt` },
      });
      expect(report.unknown.map((row) => row.reason).join("\n")).toContain(
        `the census reads output only from GitHub and from the configured Dispatch, not from ${elsewhere.host}`
      );
      expect(elsewhere.requests()).toBe(0);
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  test(
    "a pass whose output is over the bound the census reads reports UNKNOWN",
    async () => {
      const scene = withC3(roundScene(), c3Result({ output: "c3-long.txt" }));
      const long = `${scene.outputs["c3-H1.txt"]}${"x".repeat(censusModule.OUTPUT_LIMIT)}`;
      const { report, exitCode } = await rounds({
        ...scene,
        outputs: { ...scene.outputs, "c3-long.txt": long },
      });
      expect(report.unknown.map((row) => row.reason).join("\n")).toContain(
        `its body is over ${censusModule.OUTPUT_LIMIT} bytes, which the census does not read`
      );
      expect(report.rows).toEqual([]);
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  test(
    "a second round is read on its own head, and the first round's run counts for the first",
    async () => {
      const { report, exitCode } = await rounds(withSecondRound(roundScene()));
      expect(report.unknown).toEqual([]);
      expect(report.rows.map((row) => `${row.round} ${row.check} ${row.head}`)).toEqual([
        "2 c3 H2",
      ]);
      expect(exitCode).toBe(1);
    },
    SLOW
  );

  /**
   * The second round of `withSecondRound`, where `c3` holds no pass of the round's session at
   * `H2` and `carried`, where given, is the result Dispatch derives at `H2` for it: the first
   * round's pass at `H1` as Dispatch carries it to `H2`, with that pass's role, session, time and
   * reading, and `carried_from` naming `H1`. The changes each control makes are in `carried`.
   */
  const withCarriedC3 = (carried?: Record<string, unknown>): RoundScene => {
    const scene = withSecondRound(roundScene());
    const checks = scene.checks.map((check) => {
      if (check.block_id !== "c3") return check;
      const kept = (check.results as Record<string, unknown>[]).filter(
        (result) => result.commit_sha !== "H2"
      );
      return { ...check, results: carried === undefined ? kept : [...kept, carried] };
    });
    return { ...scene, checks };
  };
  const carriedC3 = (changes: Record<string, unknown> = {}): Record<string, unknown> => ({
    ...c3Result({}),
    id: "c3-round@H2",
    commit_sha: "H2",
    carried_from: "H1",
    ...changes,
  });

  test(
    "a pass of the tester's role that Dispatch carries to the round's head is that run: the check is left out and named, and nothing is listed",
    async () => {
      const { report, exitCode } = await rounds(withCarriedC3(carriedC3()));
      expect(report.unknown).toEqual([]);
      expect(report.rows).toEqual([]);
      expect(
        (report.excluded ?? []).map(
          (row) => `${row.round} ${row.check} ${row.reason} ${row.detail}`
        )
      ).toContain(
        "2 c3 a pass of the tester's role that Dispatch carries to the head from H1 is its run there c3-round@H2"
      );
      expect(exitCode).toBe(0);
    },
    SLOW
  );

  // Dispatch carries no pass across a merge that resolved a conflict, a fix of the pull request or
  // a fail, so the census sees no carried result there. The census decides no carry of its own:
  // the round's own pass at the former head is no run at the head.
  test(
    "a pass at a former head that Dispatch does not carry, as after a merge that resolved a conflict, is no run at the head: the check is listed",
    async () => {
      const { report, exitCode } = await rounds(withCarriedC3());
      expect(report.unknown).toEqual([]);
      expect(
        report.rows.map((row) => `${row.round} ${row.check} ${row.head} ${row.reason}`)
      ).toEqual(["2 c3 H2 no result of the round's session at the head"]);
      expect(exitCode).toBe(1);
    },
    SLOW
  );

  for (const [name, changes] of [
    ["an empty carried_from", { carried_from: "" }],
    ["the implementer's role", { role: "implementer", session: "ses-implementer" }],
    ["a retraction", { retracted: RETRACTION }],
    ["the check's older words", { check_words_moved: true }],
    ["another head", { commit_sha: "H3" }],
  ] as const) {
    test(
      `a carried pass with ${name} is no run of the round at the head: the check is listed`,
      async () => {
        const { report, exitCode } = await rounds(withCarriedC3(carriedC3(changes)));
        expect(report.unknown).toEqual([]);
        expect(report.rows.map((row) => `${row.round} ${row.check} ${row.head}`)).toEqual([
          "2 c3 H2",
        ]);
        expect(exitCode).toBe(1);
      },
      SLOW
    );
  }

  // A round's start is the last move into testing before its handoff, whenever that move was, and
  // a round that started before --since is left out whole. The first round starts at 10:00 and
  // ends at 10:50; the second starts at 12:00.
  for (const since of ["2026-11-24T10:30:00Z", "2026-11-24T11:00:00Z"]) {
    test(
      `a round that started before --since ${since} is left out, and the later round is read`,
      async () => {
        const { report, exitCode, keys } = await rounds({
          ...withSecondRound(roundScene()),
          since,
        });
        expect(report.unknown).toEqual([]);
        expect(report.rows.map((row) => `${row.round} ${row.check} ${row.head}`)).toEqual([
          "2 c3 H2",
        ]);
        expect(keys).toBe("ACME-1\n");
        expect(exitCode).toBe(1);
      },
      SLOW
    );
  }

  test(
    "an issue that moved into testing since --since with no handoff of a round that started then reports UNKNOWN",
    async () => {
      const scene = roundScene();
      const move = {
        id: 5,
        seq: 5,
        type: "issue.updated",
        created_at: "2026-11-24T12:00:00Z",
        payload: { status: "testing", changed: ["status"] },
      };
      const { report, exitCode } = await rounds({
        ...scene,
        since: "2026-11-24T10:30:00Z",
        events: [...scene.events, move],
      });
      expect(report.unknown.map((row) => `${row.what} ${row.reason}`)).toEqual([
        "the test handoffs the issue moved into testing since --since and holds no test handoff of a round that started then, so no round can be read",
        "the testing rounds no round of the issues that moved into testing could be read",
      ]);
      expect(report.rows).toEqual([]);
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  test(
    "a test handoff that no move into testing precedes reports UNKNOWN",
    async () => {
      const scene = withSecondRound(roundScene());
      const { report, exitCode } = await rounds({
        ...scene,
        events: scene.events.filter((event) => event.seq !== 3),
      });
      expect(report.unknown.map((row) => `${row.what} ${row.reason}`)).toEqual([
        "test handoff 1 no move into testing precedes it, so its round has no start",
      ]);
      expect(report.rows.map((row) => `${row.round} ${row.check} ${row.head}`)).toEqual([
        "2 c3 H2",
      ]);
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  test(
    "the same pass from another session is listed",
    async () => {
      const { report, exitCode } = await rounds(
        withC3(roundScene(), c3Result({ session: "ses-other" }))
      );
      expect(report.rows.map((row) => row.check)).toEqual(["c3"]);
      expect(roundRows(report)[0]).toContain("no result of the round's session at the head");
      expect(exitCode).toBe(1);
    },
    SLOW
  );

  test(
    "a pass whose output is of another head is listed",
    async () => {
      const { report, exitCode } = await rounds(
        withC3(roundScene(), c3Result({ output: "c3-H2.txt" }))
      );
      expect(roundRows(report)[0]).toContain("its output shows no run at the head");
      expect(exitCode).toBe(1);
    },
    SLOW
  );

  test(
    "a pass whose output at the head is another check's reports UNKNOWN",
    async () => {
      const { report, exitCode } = await rounds(
        withC3(roundScene(), c3Result({ output: "c1-H1.txt" }))
      );
      expect(report.unknown.map((row) => `${row.what} ${row.reason}`).join("\n")).toContain(
        "c3 at H1 its output does not show the check's procedure"
      );
      expect(report.rows).toEqual([]);
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  test(
    "a pass whose reading says it was carried is listed",
    async () => {
      const { report, exitCode } = await rounds(
        withC3(roundScene(), c3Result({ observed: "1 pass, carried from H2." }))
      );
      expect(roundRows(report)[0]).toContain("its reading carries an earlier run");
      expect(exitCode).toBe(1);
    },
    SLOW
  );

  test(
    "a pass whose output does not load reports UNKNOWN",
    async () => {
      const { report, exitCode } = await rounds(withC3(roundScene(), c3Result({})), {
        loseOutput: true,
      });
      expect(report.unknown.map((row) => `${row.what} ${row.reason}`).join("\n")).toContain("c3");
      expect(report.rows).toEqual([]);
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  test(
    "a check a workflow step records is left out, named with the step",
    async () => {
      const { report, exitCode } = await rounds(roundScene(), {
        repository: {
          ".github/workflows/record-rows.yaml": fixture("workflow-records-c3.yaml"),
        },
      });
      const excluded = report.excluded?.find((row) => row.check === "c3");
      expect(excluded?.reason).toBe("a workflow step records it");
      expect(excluded?.detail).toContain(".github/workflows/record-rows.yaml");
      expect(report.rows).toEqual([]);
      expect(report.unknown).toEqual([]);
      expect(exitCode).toBe(0);
    },
    SLOW
  );

  test(
    "a check with no ci_check whose command a job of an ordinary pull request runs is listed",
    async () => {
      const { report, exitCode } = await rounds(roundScene(), {
        repository: {
          ".github/workflows/rows.yaml": fixture("workflow-runs-c3.yaml"),
          ".github/workflows/rows-job.yaml": fixture("workflow-rows-job.yaml"),
        },
      });
      expect(report.ci?.map((row) => `${row.check} ${row.job}`)).toContain(
        "c3 .github/workflows/rows-job.yaml third-row"
      );
      expect(roundRows(report)).toEqual([
        "c3 a job of an ordinary pull request runs its command, and it carries no ci_check",
      ]);
      expect(report.rows[0]?.step).toBe("jobs");
      expect(exitCode).toBe(1);
    },
    SLOW
  );

  test(
    "a ci_check that names a job which does not run the check's proof is listed",
    async () => {
      const scene = roundScene();
      const checks = scene.checks.map((check) =>
        check.block_id === "c5" ? { ...check, ci_check: "job-that-does-not-exist" } : check
      );
      const { report, exitCode } = await rounds({ ...scene, checks });
      expect(roundRows(report)).toContain(
        "c5 its ci_check names job-that-does-not-exist, and no job of that name runs its command on an ordinary pull request"
      );
      expect(exitCode).toBe(1);
    },
    SLOW
  );

  /** A pass the implementer recorded on `c5` during the first round. `c5` carries `ci_check` now,
   *  and the attribute is part of its words, so the pass reads them moved. */
  const c5Recorded = {
    check_words_moved: true,
    id: "c5-implementer",
    session: "ses-implementer",
    actor: { kind: "session", id: "ses-implementer" },
    role: "implementer",
    verdict: "pass",
    commit_sha: "H1",
    created_at: "2026-11-24T10:05:00Z",
    run: "bun test fixtures/c5.test.ts",
    observed: "1 pass.",
  };

  test(
    "a result a role recorded during the round on a check that carries ci_check is listed",
    async () => {
      const { report, exitCode } = await rounds(withResult(roundScene(), "c5", c5Recorded));
      expect(roundRows(report)).toContain(
        "c5 a role recorded a result on it during the round, so it carried no ci_check when that result was written"
      );
      expect(exitCode).toBe(1);
    },
    SLOW
  );

  test(
    "a retracted result a role recorded during the round on a check that carries ci_check is listed too",
    async () => {
      const { report, exitCode } = await rounds(
        withResult(roundScene(), "c5", { ...c5Recorded, retracted: RETRACTION })
      );
      expect(roundRows(report)).toContain(
        "c5 a role recorded a result on it during the round, so it carried no ci_check when that result was written"
      );
      expect(exitCode).toBe(1);
    },
    SLOW
  );

  // A result Dispatch derives from the CI run of a check CI proves, as GET .../results gives it:
  // stored nowhere, its actor the GitHub App that made the run, and no session.
  test(
    "a result Dispatch derived from c5's CI run during the round is no result a role recorded, and is not listed",
    async () => {
      const derived = {
        id: "ci-run:7001",
        session: "",
        actor: { kind: "github_app", id: "github-actions" },
        role: "ci",
        verdict: "pass",
        commit_sha: "H1",
        created_at: "2026-11-24T10:05:00Z",
        run: "test",
        observed: "success",
      };
      const { report } = await rounds(withResult(roundScene(), "c5", derived));
      expect(report.unknown).toEqual([]);
      expect(report.rows.filter((row) => row.check === "c5")).toEqual([]);
    },
    SLOW
  );

  for (const [title, body] of [
    [
      "a job that never runs",
      "    if: false\n    steps:\n      - run: bun test fixtures/c3.test.ts\n",
    ],
    [
      "a step that never runs",
      `    steps:\n      - if: \${{ false }}\n        run: bun test fixtures/c3.test.ts\n`,
    ],
    [
      "a step that only prints the command",
      "    steps:\n      - run: echo 'bun test fixtures/c3.test.ts'\n",
    ],
  ] as const) {
    test(
      `${title} proves nothing, so the round still needs its run`,
      async () => {
        const { report, exitCode } = await rounds(roundScene(), {
          repository: { ".github/workflows/rows.yaml": pullRequestJob("rows", body) },
        });
        expect(report.ci?.map((row) => row.check)).not.toContain("c3");
        expect(roundRows(report)).toEqual(["c3 no result of the round's session at the head"]);
        expect(exitCode).toBe(1);
      },
      SLOW
    );
  }

  test(
    "a job under a condition the census cannot read reports UNKNOWN",
    async () => {
      const body = `    if: \${{ needs.changes.outputs.rows == 'true' }}\n    steps:\n      - run: bun test fixtures/c3.test.ts\n`;
      const { report, exitCode } = await rounds(roundScene(), {
        repository: { ".github/workflows/rows.yaml": pullRequestJob("rows", body) },
      });
      expect(report.unknown.map((row) => row.reason).join("\n")).toContain(
        "needs.changes.outputs.rows"
      );
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  // The reviewer's four forms: a workflow line names c3's command, and it may never run.
  for (const [title, workflow, reason] of [
    [
      "a command after false &&",
      pullRequestWorkflow(
        workflowJob("rows", "", "      - run: false && bun test fixtures/c3.test.ts\n")
      ),
      `${ROWS_STEP}: its run is not the check's command alone: "false && bun test fixtures/c3.test.ts"`,
    ],
    [
      "a command after true ||",
      pullRequestWorkflow(
        workflowJob("rows", "", "      - run: true || bun test fixtures/c3.test.ts\n")
      ),
      `${ROWS_STEP}: its run is not the check's command alone: "true || bun test fixtures/c3.test.ts"`,
    ],
    [
      "a command after exit 0",
      pullRequestWorkflow(
        workflowJob(
          "rows",
          "",
          "      - name: Run the third row\n        run: |\n          exit 0\n          bun test fixtures/c3.test.ts\n"
        )
      ),
      `${ROWS}, job rows, step "Run the third row": its run is not the check's command alone: "exit 0\\nbun test fixtures/c3.test.ts"`,
    ],
    [
      "a job whose needed job never runs",
      pullRequestWorkflow(
        workflowJob("changes", "    if: false\n", "      - run: echo changes\n") +
          workflowJob("rows", "    needs: [changes]\n", C3_STEP)
      ),
      `${ROWS_STEP}: job rows needs changes, which never runs: false`,
    ],
  ] as const) {
    test(
      `${title} is no proof of CI's: the census names the step it cannot judge`,
      async () => {
        const { report, exitCode } = await rounds(c3OfRows(), { repository: { [ROWS]: workflow } });
        expect(report.ci?.map((row) => row.check)).toEqual(["c5"]);
        expect(cannotJudge(report)).toEqual([
          `c3 at H1 cannot judge whether CI proves it: ${reason}`,
        ]);
        expect(exitCode).toBe(3);
      },
      SLOW
    );
  }

  // A check whose own run is not one simple command is proved by no step, not even a step that
  // runs the same script: its test may never run, or its failure may not fail the job.
  for (const run of [
    "false && bun test fixtures/c3.test.ts",
    "bun test fixtures/c3.test.ts || true",
  ]) {
    test(
      `a step that runs the check's own compound run, ${run}, is no proof of CI's`,
      async () => {
        const workflow = pullRequestWorkflow(workflowJob("rows", "", `      - run: ${run}\n`));
        const { report, exitCode } = await rounds(c3OfRows("rows", run), {
          repository: { [ROWS]: workflow },
        });
        expect(report.ci?.map((row) => row.check)).toEqual(["c5"]);
        expect(cannotJudge(report)).toEqual([
          `c3 at H1 cannot judge whether CI proves it: ${ROWS_STEP}: the check's run is not one simple command (it holds a shell operator, "${run.includes("&") ? "&" : "|"}"), so no step proves it: ${JSON.stringify(run)}`,
        ]);
        expect(exitCode).toBe(3);
      },
      SLOW
    );
  }

  for (const [title, workflow] of [
    [
      "a rows job that runs c3's command alone",
      pullRequestWorkflow(workflowJob("rows", "", C3_STEP)),
    ],
    [
      "a rows job whose needed job has no if",
      pullRequestWorkflow(
        workflowJob("changes", "", "      - run: echo changes\n") +
          workflowJob("rows", "    needs: [changes]\n", C3_STEP)
      ),
    ],
  ] as const) {
    test(
      `${title} proves c3, and the run is clean`,
      async () => {
        const { report, exitCode } = await rounds(c3OfRows(), { repository: { [ROWS]: workflow } });
        expect(report.unknown).toEqual([]);
        expect(report.rows).toEqual([]);
        expect(report.ci?.map((row) => `${row.check} ${row.job}`)).toEqual([
          `c3 ${ROWS} rows`,
          "c5 .github/workflows/ci.yaml test",
        ]);
        expect(exitCode).toBe(0);
      },
      SLOW
    );
  }

  test(
    "with no rows job c3 is listed, and CI proves c5 alone",
    async () => {
      const { report, exitCode } = await rounds(c3OfRows());
      expect(report.unknown).toEqual([]);
      expect(report.ci?.map((row) => row.check)).toEqual(["c5"]);
      expect(roundRows(report)).toEqual([
        "c3 its ci_check names rows, and no job of that name runs its command on an ordinary pull request",
        "c3 no result of the round's session at the head",
      ]);
      expect(exitCode).toBe(1);
    },
    SLOW
  );

  test(
    "a step that runs one command whose word holds an escaped ; names no other command",
    async () => {
      // The step's one command is `echo` with the word `x;bun`, not `echo x` and then c3's command.
      const workflow = pullRequestWorkflow(
        workflowJob("rows", "", "      - run: echo x\\;bun test fixtures/c3.test.ts\n")
      );
      const { report, exitCode } = await rounds(c3OfRows(), { repository: { [ROWS]: workflow } });
      expect(report.unknown).toEqual([]);
      expect(report.ci?.map((row) => row.check)).toEqual(["c5"]);
      expect(roundRows(report)).toEqual([
        "c3 its ci_check names rows, and no job of that name runs its command on an ordinary pull request",
        "c3 no result of the round's session at the head",
      ]);
      expect(exitCode).toBe(1);
    },
    SLOW
  );

  // The same class: forms that let CI pass without c3's command running and passing at the root.
  const stepWith = (keys: string): string =>
    pullRequestWorkflow(workflowJob("rows", "", `${C3_STEP}${keys}`));
  const jobWith = (keys: string): string => pullRequestWorkflow(workflowJob("rows", keys, C3_STEP));
  const needingChanges = (changes: string): string =>
    pullRequestWorkflow(`${changes}${workflowJob("rows", "    needs: changes\n", C3_STEP)}`);
  for (const [title, files, reason] of [
    [
      "a command whose failure is ignored",
      {
        [ROWS]: pullRequestWorkflow(
          workflowJob("rows", "", "      - run: bun test fixtures/c3.test.ts || true\n")
        ),
      },
      `${ROWS_STEP}: its run is not the check's command alone: "bun test fixtures/c3.test.ts || true"`,
    ],
    [
      "a command with an expression after it",
      {
        [ROWS]: pullRequestWorkflow(
          workflowJob(
            "rows",
            "",
            `      - run: bun test fixtures/c3.test.ts \${{ inputs.extra }}\n`
          )
        ),
      },
      `${ROWS_STEP}: its run holds a \${{ }} expression: "bun test fixtures/c3.test.ts \${{ inputs.extra }}"`,
    ],
    [
      "a step under a condition the census cannot read",
      {
        [ROWS]: pullRequestWorkflow(
          workflowJob(
            "rows",
            "",
            "      - if: github.event.pull_request.head.repo.fork == false\n        run: bun test fixtures/c3.test.ts\n"
          )
        ),
      },
      `${ROWS_STEP}: the step runs under a condition the census cannot read: github.event.pull_request.head.repo.fork == false`,
    ],
    [
      "a step that continues on error",
      { [ROWS]: stepWith("        continue-on-error: true\n") },
      `${ROWS_STEP}: the step sets continue-on-error: true`,
    ],
    [
      "a job that continues on error",
      { [ROWS]: jobWith("    continue-on-error: true\n") },
      `${ROWS_STEP}: job rows sets continue-on-error: true`,
    ],
    [
      "a step with a shell of its own",
      { [ROWS]: stepWith("        shell: bash\n") },
      `${ROWS_STEP}: the step sets shell: bash`,
    ],
    [
      "a step in another folder",
      { [ROWS]: stepWith("        working-directory: fixtures\n") },
      `${ROWS_STEP}: the step sets working-directory: fixtures`,
    ],
    [
      "a job whose defaults put its steps in another folder",
      { [ROWS]: jobWith("    defaults:\n      run:\n        working-directory: fixtures\n") },
      `${ROWS_STEP}: the defaults.run of job rows sets working-directory: fixtures`,
    ],
    [
      "a job whose defaults give its steps another shell",
      { [ROWS]: jobWith("    defaults:\n      run:\n        shell: sh\n") },
      `${ROWS_STEP}: the defaults.run of job rows sets shell: sh`,
    ],
    [
      "a workflow whose defaults put its steps in another folder",
      {
        [ROWS]: pullRequestWorkflow(
          workflowJob("rows", "", C3_STEP),
          "defaults:\n  run:\n    working-directory: fixtures\n"
        ),
      },
      `${ROWS_STEP}: the defaults.run of ${ROWS} sets working-directory: fixtures`,
    ],
    [
      "a workflow whose defaults give its steps another shell",
      {
        [ROWS]: pullRequestWorkflow(
          workflowJob("rows", "", C3_STEP),
          "defaults:\n  run:\n    shell: sh\n"
        ),
      },
      `${ROWS_STEP}: the defaults.run of ${ROWS} sets shell: sh`,
    ],
    [
      "a job whose needed job runs under a condition the census cannot read",
      {
        [ROWS]: needingChanges(
          workflowJob(
            "changes",
            "    if: github.event.pull_request.head.repo.fork == false\n",
            "      - run: echo changes\n"
          )
        ),
      },
      `${ROWS_STEP}: job rows needs changes, which runs under a condition the census cannot read: github.event.pull_request.head.repo.fork == false`,
    ],
    [
      "a job whose needed job runs only with a label",
      {
        [ROWS]: needingChanges(
          workflowJob(
            "changes",
            "    if: contains(github.event.pull_request.labels.*.name, 'full-ci')\n",
            "      - run: echo changes\n"
          )
        ),
      },
      `${ROWS_STEP}: job rows needs changes, which runs only on another event, a label or the merge queue: contains(github.event.pull_request.labels.*.name, 'full-ci')`,
    ],
    [
      "a job whose needed job continues on error",
      {
        [ROWS]: needingChanges(
          workflowJob("changes", "    continue-on-error: true\n", "      - run: echo changes\n")
        ),
      },
      `${ROWS_STEP}: job rows needs changes, which sets continue-on-error: true`,
    ],
    [
      "a job whose needed job calls another repository's workflow",
      {
        [ROWS]: needingChanges(
          "  changes:\n    uses: example/ci/.github/workflows/changes.yaml@main\n"
        ),
      },
      `${ROWS_STEP}: job rows needs changes, which calls example/ci/.github/workflows/changes.yaml@main, whose jobs the census does not judge for it`,
    ],
    [
      "a job that needs a job the workflow lacks",
      { [ROWS]: needingChanges("") },
      `${ROWS_STEP}: job rows needs changes, which the workflow does not hold`,
    ],
    [
      "a job in a cycle of needs",
      {
        [ROWS]: needingChanges(
          workflowJob("changes", "    needs: rows\n", "      - run: echo changes\n")
        ),
      },
      `${ROWS_STEP}: job rows needs changes, and job changes needs rows, in a cycle`,
    ],
    [
      "a job whose needed job needs a job that never runs",
      {
        [ROWS]: needingChanges(
          workflowJob("base", "    if: false\n", "      - run: echo base\n") +
            workflowJob("changes", "    needs: base\n", "      - run: echo changes\n")
        ),
      },
      `${ROWS_STEP}: job rows needs changes, and job changes needs base, which never runs: false`,
    ],
  ] as const) {
    test(
      `${title} is no proof of CI's: the census names the step it cannot judge`,
      async () => {
        const { report, exitCode } = await rounds(c3OfRows(), { repository: files });
        expect(report.ci?.map((row) => row.check)).toEqual(["c5"]);
        expect(cannotJudge(report)).toEqual([
          `c3 at H1 cannot judge whether CI proves it: ${reason}`,
        ]);
        expect(exitCode).toBe(3);
      },
      SLOW
    );
  }

  test(
    "a called workflow whose caller job needs a job that never runs is no proof of CI's: the census names the step it cannot judge",
    async () => {
      const { report, exitCode } = await rounds(c3OfRows("rows / third-row"), {
        repository: {
          [ROWS]: pullRequestWorkflow(
            `${workflowJob("changes", "    if: false\n", "      - run: echo changes\n")}  rows:\n    needs: changes\n    uses: ./.github/workflows/rows-job.yaml\n`
          ),
          ".github/workflows/rows-job.yaml": fixture("workflow-rows-job.yaml"),
        },
      });
      expect(report.ci?.map((row) => row.check)).toEqual(["c5"]);
      expect(cannotJudge(report)).toEqual([
        `c3 at H1 cannot judge whether CI proves it: .github/workflows/rows-job.yaml, job third-row (called by ${ROWS} job rows), step "Run the third row": job rows needs changes, which never runs: false`,
      ]);
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  test(
    "a step the census cannot judge is listed even where another step proves the check",
    async () => {
      const workflow = pullRequestWorkflow(
        workflowJob("rows", "", `${C3_STEP}      - run: false && bun test fixtures/c3.test.ts\n`)
      );
      const { report, exitCode } = await rounds(c3OfRows(), { repository: { [ROWS]: workflow } });
      expect(report.ci?.map((row) => row.check)).toEqual(["c3", "c5"]);
      expect(cannotJudge(report)).toEqual([
        `c3 at H1 cannot judge whether CI proves it: ${ROWS}, job rows, step 2: its run is not the check's command alone: "false && bun test fixtures/c3.test.ts"`,
      ]);
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  // A recording step is of the same class: it leaves c3 out only as one dispatch result alone.
  const RECORDS = ".github/workflows/record-rows.yaml";
  const ISSUE = roundScene().issue;
  /** A `dispatch result` that records a pass of the round's issue at a commit, with `flags`. */
  const recording = (flags: string): string =>
    `dispatch result --issue ${ISSUE} --role tester --commit ${"1".repeat(40)} ${flags}`;
  /** A workflow whose one step's run is `script`, as a scalar. */
  const recordingStep = (script: string): string =>
    pullRequestWorkflow(workflowJob("rows", "", `      - run: ${script}\n`));
  for (const [title, workflow, reason] of [
    [
      "a step that runs c3 and records it in one script",
      pullRequestWorkflow(
        workflowJob(
          "rows",
          "",
          '      - name: Run the third row and record it\n        run: |\n          bun test fixtures/c3.test.ts > rows.txt\n          dispatch result --check c3 --verdict pass \\\n            --commit "$GITHUB_SHA" --observed-file rows.txt\n'
        )
      ),
      `${RECORDS}, job rows, step "Run the third row and record it" records it: its run is not one dispatch result command alone`,
    ],
    [
      "a dry run of the record",
      pullRequestWorkflow(
        workflowJob(
          "rows",
          "",
          "      - run: |\n          dispatch result --check c3 --verdict pass --dry-run\n"
        )
      ),
      `${RECORDS}, job rows, step 1 records it: its dispatch result records nothing with --dry-run`,
    ],
    [
      "a record of another check that names c3 in its words",
      pullRequestWorkflow(
        workflowJob(
          "rows",
          "",
          `      - run: |\n          dispatch result --check c1 --verdict pass --observed "c3 too"\n`
        )
      ),
      `${RECORDS}, job rows, step 1 records it: its dispatch result does not name it as its one --check`,
    ],
    [
      "a record in a job whose needed job never runs",
      pullRequestWorkflow(
        workflowJob("changes", "    if: false\n", "      - run: echo changes\n") +
          workflowJob(
            "rows",
            "    needs: changes\n",
            `      - run: ${recording("--check c3 --verdict pass")}\n`
          )
      ),
      `${RECORDS}, job rows, step 1 records it: job rows needs changes, which never runs: false`,
    ],
    [
      "a record whose --check is only words of its observation",
      recordingStep(recording('--verdict pass --observed "mentions --check c3 here"')),
      `${RECORDS}, job rows, step 1 records it: its dispatch result does not name it as its one --check`,
    ],
    [
      "a record whose commit is a shell variable",
      recordingStep(
        `dispatch result --issue ${ISSUE} --check c3 --role tester --verdict pass --commit "$GITHUB_SHA"`
      ),
      `${RECORDS}, job rows, step 1 records it: its run is not one dispatch result command alone (it holds a $ expansion, "$")`,
    ],
    [
      "a record whose observation is a glob",
      recordingStep(recording("--check c3 --verdict pass --observed-file rows*.txt")),
      `${RECORDS}, job rows, step 1 records it: its run is not one dispatch result command alone (it holds a glob, "*")`,
    ],
    [
      "a record of c3 on another issue",
      recordingStep(
        `dispatch result --issue 'example/other#2' --check c3 --role tester --verdict pass --commit ${"1".repeat(40)}`
      ),
      `${RECORDS}, job rows, step 1 records it: its dispatch result records on example/other#2, not ${ISSUE}`,
    ],
    [
      "a record that dispatch refuses",
      recordingStep(`dispatch result --issue ${ISSUE} --check c3 --verdict pass`),
      `${RECORDS}, job rows, step 1 records it: dispatch refuses its arguments: recording a result needs role, commit`,
    ],
  ] as const) {
    test(
      `${title} leaves c3 in the round: the census names the step it cannot judge`,
      async () => {
        const { report, exitCode } = await rounds(roundScene(), {
          repository: { [RECORDS]: workflow },
        });
        expect(report.excluded?.map((row) => row.check)).not.toContain("c3");
        expect(cannotJudge(report).join("\n")).toContain(`c3 at H1 cannot judge whether ${reason}`);
        expect(exitCode).toBe(3);
      },
      SLOW
    );
  }

  for (const [title, script] of [
    ["a scalar run that is one dispatch result alone", recording("--check c3 --verdict pass")],
    ["a record whose --check is written --check=c3", recording("--check=c3 --verdict pass")],
    [
      "a record whose quoted observation comes before its --check",
      recording("--observed 'one pass, two words' --check c3 --verdict pass"),
    ],
  ] as const) {
    test(
      `${title} leaves c3 out`,
      async () => {
        const { report, exitCode } = await rounds(roundScene(), {
          repository: { [RECORDS]: recordingStep(script) },
        });
        const excluded = report.excluded?.find((row) => row.check === "c3");
        expect(excluded?.reason).toBe("a workflow step records it");
        expect(excluded?.detail).toContain(`${RECORDS}, job rows, step 1`);
        expect(report.unknown).toEqual([]);
        expect(report.rows).toEqual([]);
        expect(exitCode).toBe(0);
      },
      SLOW
    );
  }

  test(
    "a record that names no check leaves c3 in the round, and the census lists it",
    async () => {
      const { report, exitCode } = await rounds(roundScene(), {
        repository: { [RECORDS]: recordingStep("dispatch result --verdict pass --observed note") },
      });
      expect(report.excluded?.map((row) => row.check)).not.toContain("c3");
      expect(report.unknown).toEqual([]);
      expect(roundRows(report)).toEqual(["c3 no result of the round's session at the head"]);
      expect(exitCode).toBe(1);
    },
    SLOW
  );

  test(
    "a workflow that does not parse reports UNKNOWN",
    async () => {
      const { report, exitCode } = await rounds(roundScene(), {
        repository: { ".github/workflows/broken.yaml": "on: [pull_request\njobs: {\n" },
      });
      expect(report.unknown.map((row) => row.reason).join("\n")).toContain(
        ".github/workflows/broken.yaml"
      );
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  test(
    "a plan that gives the check one run at a head leaves it out, naming the sentence",
    async () => {
      const { report, exitCode } = await rounds({
        ...roundScene(),
        plan: fixture("round-plan-one-run.md"),
      });
      const excluded = report.excluded?.find((row) => row.check === "c3");
      expect(excluded?.reason).toBe("its plan gives it one run at a head");
      expect(excluded?.detail).toContain("`c3` runs once at the head, by the implementer.");
      expect(report.rows).toEqual([]);
      expect(exitCode).toBe(0);
    },
    SLOW
  );
});

describe("the shell reader", () => {
  test("an escaped ; is a word's, in the step finder and in the judge alike", () => {
    expect(censusModule.commandsOf("bun test a\\;b")).toEqual([["bun", "test", "a;b"]]);
    expect(censusModule.simpleCommandOf("bun test a\\;b")).toEqual({
      words: ["bun", "test", "a;b"],
    });
  });

  test("a bare ; splits two commands, in the step finder and in the judge alike", () => {
    expect(censusModule.commandsOf("bun test a;b")).toEqual([["bun", "test", "a"], ["b"]]);
    expect(censusModule.simpleCommandOf("bun test a;b")).toEqual({
      cannot: 'a shell operator, ";"',
    });
  });
});

describe("the modes", () => {
  test(
    "a mode the census does not have is refused, and reads and writes nothing",
    async () => {
      let requests = 0;
      const server = Bun.serve({
        port: 0,
        fetch() {
          requests += 1;
          return new Response("not found", { status: 404 });
        },
      });
      servers.push(server);
      const environment = {
        DISPATCH_URL: `http://127.0.0.1:${server.port}`,
        DISPATCH_TOKEN: "token",
      };
      const out = makeDirectory();
      const bare = await runCensus(["prompts"], environment);
      expect(bare.stderr).toContain("no such mode: prompts. The modes are texts and rounds.");
      expect(bare.stdout).toBe("");
      expect(bare.exitCode).toBe(2);
      // A call with options the census does not take is refused too.
      const flagged = await runCensus(
        ["prompts", "--merge", "HEAD", "--after", "4230", "--repo", makeDirectory(), "--out", out],
        environment
      );
      expect(flagged.stdout).toBe("");
      expect(flagged.exitCode).toBe(2);
      expect(readdirSync(out)).toEqual([]);
      expect(requests).toBe(0);
    },
    SLOW
  );
});

describe("an error that stops the run", () => {
  /** The arguments of a rounds run over the planted round and checkout, writing to `out`. */
  const cleanRound = (out: string): string[] => [
    "rounds",
    "--project",
    "ACME",
    "--since",
    roundScene().since,
    "--repo",
    plantRepository(ROUND_REPOSITORY),
    "--out",
    out,
  ];

  test(
    "Dispatch not configured is UNKNOWN with the reason, and exits 3",
    async () => {
      const home = makeDirectory();
      const {
        CLAUDE_CONFIG_DIR: _claudeConfigDir,
        DISPATCH_TOKEN: _dispatchToken,
        DISPATCH_TOKEN_FILE: _dispatchTokenFile,
        DISPATCH_URL: _dispatchUrl,
        ENVOY_CONFIG_FILE: _envoyConfigFile,
        OMP_PROFILE: _ompProfile,
        PI_CODING_AGENT_DIR: _piCodingAgentDir,
        XDG_CONFIG_HOME: _xdgConfigHome,
        ...environment
      } = process.env;
      const out = makeDirectory();
      const run = Bun.spawn(["bun", script, ...cleanRound(out), "--json"], {
        cwd: home,
        env: { ...environment, HOME: home },
        stdout: "pipe",
        stderr: "pipe",
      });
      const [stdout, exitCode] = await Promise.all([new Response(run.stdout).text(), run.exited]);
      const report = JSON.parse(stdout) as CensusReport;
      expect(report.complete).toBe(false);
      expect(report.rows).toEqual([]);
      expect(report.unknown.map((row) => row.what)).toEqual(["the run"]);
      expect(report.unknown[0]?.reason).toContain("Dispatch is not configured");
      expect(readdirSync(out)).toEqual([]);
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  test(
    "a result whose time does not parse is UNKNOWN with the reason, and exits 3",
    async () => {
      const scene = withC3(roundScene(), { ...c3Result({}), created_at: "not a time" });
      const { report, exitCode } = await census(cleanRound(makeDirectory()), stubRounds(scene));
      expect(report.unknown).toEqual([
        {
          issue: "",
          what: "the run",
          reason: "the created_at of result c3-round must be an ISO timestamp: not a time",
        },
      ]);
      expect(exitCode).toBe(3);
    },
    SLOW
  );

  test(
    "a write to --out that fails is UNKNOWN with the reason, and exits 3",
    async () => {
      const out = join(makeDirectory(), "a-file");
      writeFileSync(out, "");
      const { report, exitCode } = await census(
        cleanRound(out),
        stubRounds(withC3(roundScene(), c3Result({})))
      );
      expect(report.unknown.map((row) => row.what)).toEqual(["the run"]);
      expect(report.unknown[0]?.reason).toContain(out);
      expect(exitCode).toBe(3);
    },
    SLOW
  );
});
