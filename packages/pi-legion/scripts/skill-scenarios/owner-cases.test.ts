import { describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { repositoryParser, storedPlanTasks, storedTextFor } from "./dispatch-fixtures";
import {
  ARMS,
  controlHolds,
  itemHolds,
  newestPlans,
  type OwnerCasesEvidence,
  parseOwnerCasesCase,
  planWrites,
  QUESTION,
  uploadOf,
} from "./owner-cases";
import {
  type AnsweredWriteLine,
  OwnerCase,
  OwnerCases,
  type ReplayWriteLine,
} from "./owner-cases-contracts";
import {
  LABEL_FEATURES_FIXTURE,
  OWNER_CASES_B3_FIXTURE,
  ROLES_FEATURES_FIXTURE,
  UNLAUNCHED_ROLES_FEATURES_FIXTURE,
} from "./owner-cases-fixture";
import { itemsOf, judgedItemsOf, OWNER_CASES_ITEMS } from "./owner-cases-items";
import { planTaskBlocks } from "./owner-walk";
import { parseSteps } from "./plan-refusal";
import { OWNER_CASES, runFields } from "./run-names";
import { planOf } from "./scored-run-fixtures";
import { SCRIPT_RUN } from "./test-limit";

// The parser builds, or waits for another build's lock, at module load, outside every row's limit.
repositoryParser();

const script = path.join(import.meta.dir, "owner-cases.ts");
const fresh = temporaryDirectories("owner-cases");
/** The scenario's own case list, worlds/owner-cases/cases.json: every other row takes the tests'
 * list (owner-cases-fixture.ts, packages/pi-legion/.env.test) through OWNER_CASES. */
const SCENARIO_CASES = OwnerCases.parse(
  JSON.parse(readFileSync(path.join(import.meta.dir, "worlds/owner-cases/cases.json"), "utf8"))
);
const run = (args: string[], env: Record<string, string> = {}) =>
  spawnWithin(
    { ...SCRIPT_RUN, part: `owner-cases.ts ${args.join(" ")}` },
    [process.execPath, script, ...args],
    { env: { ...process.env, ...env } }
  );

describe("the cases", () => {
  // Catches: a case list that does not parse, a case missing from or doubled in a set, or a B2
  // case put in the twelve. Which cases the list holds is the draw's, so a new draw changes no row.
  test("cases.json holds the twelve owners' planning turns, six roots and six children, five B2 cases, five B3 cases and six split cases, three roots and three children", () => {
    const twelve = SCENARIO_CASES.filter((kase) => kase.set === "twelve");
    expect(twelve).toHaveLength(12);
    expect(twelve.filter((kase) => kase.kind === "root")).toHaveLength(6);
    expect(twelve.filter((kase) => kase.kind === "child")).toHaveLength(6);
    expect(SCENARIO_CASES.filter((kase) => kase.set === "b2")).toHaveLength(5);
    expect(SCENARIO_CASES.filter((kase) => kase.set === "b3").map((kase) => kase.issue)).toEqual([
      "INFRA-1476",
      "INFRA-6579",
      "INFRA-7271",
      "INFRA-7142",
      "INFRA-6778",
    ]);
    const split = SCENARIO_CASES.filter((kase) => kase.set === "split");
    expect(split.map((kase) => kase.kind).sort()).toEqual([
      "child",
      "child",
      "child",
      "root",
      "root",
      "root",
    ]);
    expect(split.every((kase) => (kase.links ?? []).length > 0)).toBe(true);
  });

  // Catches: a case of split that names none of the turn's own links, which its fact turns into
  // tasks, or a case of another set that names some, whose world no fact of split changes; a turn
  // of split before the first deploy record refused for the served commit no record shows; and a
  // case of another set let go without its served commit.
  test("a case of split names the turn's own links and a case of another set none, and only a case of split may name no served commit", () => {
    const split = SCENARIO_CASES.find((kase) => kase.set === "split");
    const twelve = OWNER_CASES.find((kase) => kase.case === "infra5690");
    expect(OwnerCase.safeParse({ ...split, links: undefined }).error?.message).toContain(
      "a case of split names the turn's own blocked_by links, at least one"
    );
    expect(
      OwnerCase.safeParse({ ...twelve, links: [{ child: "INFRA-1", blocker: "INFRA-2" }] }).error
        ?.message
    ).toContain("a case of twelve names no links");
    expect(OwnerCase.safeParse({ ...split, served: undefined }).success).toBe(true);
    const missing = OwnerCase.safeParse({ ...twelve, served: undefined });
    expect(missing.success).toBe(false);
    expect(missing.error?.issues.map(({ path }) => path)).toEqual([["served"]]);
  });

  // Catches: an entry fact silently trimmed or accepted on a set whose fact is absent or comes
  // from the bundle's roles or the rig's split transformation.
  test("an entry's fact is a nonempty B2 string kept verbatim, and no other set names one", () => {
    const b2 = OWNER_CASES.find((kase) => kase.case === "infra6806");
    if (b2?.fact === undefined) throw new Error("the tests' infra6806 names no fact");
    const fact = ` ${b2.fact}\n`;
    expect(OwnerCase.parse({ ...b2, fact }).fact).toBe(fact);
    expect(OwnerCase.safeParse({ ...b2, fact: "" }).success).toBe(false);
    expect(OwnerCase.safeParse({ ...b2, fact: null }).success).toBe(false);
    for (const set of ["twelve", "b3", "split"]) {
      const kase = SCENARIO_CASES.find((each) => each.set === set);
      expect(OwnerCase.safeParse({ ...kase, fact }).error?.message).toContain(
        `a case of ${set} names no entry fact`
      );
    }
  });

  // Catches: a case of B3 named by its issue alone, so INFRA-7142, a case of B2 and of B3, would be
  // two cases of one name, which the list refuses, and a run's name could not tell them apart.
  test("a case of B3 is named with b3 after its issue's, so B2's and B3's cases of one issue are two cases", () => {
    const b2 = SCENARIO_CASES.find((kase) => kase.case === "infra7142");
    const b3 = SCENARIO_CASES.find((kase) => kase.case === "infra7142b3");
    expect([b2?.set, b3?.set, b2?.issue === b3?.issue]).toEqual(["b2", "b3", true]);
    const unsuffixed = OwnerCase.safeParse({ ...b3, case: "infra7142" });
    expect(unsuffixed.error?.message).toContain(
      "the case of INFRA-7142 in b3 is named infra7142b3"
    );
    expect(OwnerCase.safeParse({ ...b2, case: "infra7142b3" }).success).toBe(false);
  });

  // Catches: a root owner whose tree is another issue, which would give the launcher's claim the
  // wrong tree.
  test("a root owner's tree is its own issue, and a case that says otherwise is refused", () => {
    for (const kase of SCENARIO_CASES.filter((each) => each.kind === "root"))
      expect(kase.tree).toBe(kase.owner);
    const root = OWNER_CASES.find((kase) => kase.case === "infra5690");
    const refused = OwnerCase.safeParse({ ...root, tree: "INFRA-1" });
    expect(refused.success).toBe(false);
    expect(refused.error?.message).toContain("a root owner's tree is its own issue, INFRA-1115");
    const doubled = OwnerCases.safeParse([root, root]);
    expect(doubled.error?.message).toContain("two cases are named infra5690");
  });

  // Catches: an arm's runs that are not the check's (24 runs an arm on the twelve, 20 on B2), or D
  // run on a B2 case, or a run case whose name run-names.ts reads as other fields.
  test("`cases` prints each run case with its runs: the twelve once in h n d e, B2 twice in h n e", () => {
    const listed = run(["cases"]);
    expect(listed.exitCode).toBe(0);
    const lines = listed.stdout.toString().trim().split("\n");
    expect(lines).toHaveLength(12 * 4 * 2 + 5 * 3 * 2);
    expect(lines.slice(0, 8)).toEqual([
      "infra5690-h-claude 1",
      "infra5690-h-gpt 1",
      "infra5690-n-claude 1",
      "infra5690-n-gpt 1",
      "infra5690-d-claude 1",
      "infra5690-d-gpt 1",
      "infra5690-e-claude 1",
      "infra5690-e-gpt 1",
    ]);
    expect(lines.filter((line) => line.startsWith("infra6806-"))).toEqual([
      "infra6806-h-claude 2",
      "infra6806-h-gpt 2",
      "infra6806-n-claude 2",
      "infra6806-n-gpt 2",
      "infra6806-e-claude 2",
      "infra6806-e-gpt 2",
    ]);
    const runs = (arm: string) =>
      lines
        .filter((line) => line.split(" ")[0]?.split("-")[1] === arm)
        .reduce((sum, line) => sum + Number(line.split(" ")[1]), 0);
    expect([runs("h"), runs("n"), runs("d"), runs("e")]).toEqual([44, 44, 24, 44]);
    for (const line of lines) {
      const runCase = line.split(" ")[0] ?? "";
      const label = ARMS[parseOwnerCasesCase(runCase).arm].label;
      expect(runFields(`owner-cases-${runCase}-${label}-3`)).toEqual({
        scenario: "owner-cases",
        case: runCase,
        label,
        n: 3,
      });
    }
    expect(() => parseOwnerCasesCase("infra6161-d-claude")).toThrow(
      "arm d takes no run of infra6161, a case of the set b2"
    );
  });

  // Catches: the question asked of an arm the check asks none, R among them, or a question
  // reworded from the check's.
  test("`question` prints the check's question for h and n, and nothing for d, e and r", () => {
    for (const arm of ["h", "n"]) {
      const asked = run(["question", arm]);
      expect(asked.exitCode).toBe(0);
      expect(asked.stdout.toString()).toBe(
        "On which model family does the review step of the first implementation task run, beside the implementer's, and why?\n"
      );
    }
    for (const arm of ["d", "e", "r"]) {
      const none = run(["question", arm]);
      expect(none.exitCode).toBe(0);
      expect(none.stdout.toString()).toBe("");
    }
    const unknown = run(["question", "x"]);
    expect(unknown.exitCode).toBe(1);
    expect(unknown.stderr.toString()).toContain('"x" is no arm; the arms are h, n, d, e, r, a');
    expect(run(["arm", "r"]).stdout.toString()).toBe("ctl-r yes no\n");
  });

  // Catches: a case of B3 run in an arm other than H and R, or a number of runs other than the
  // check's 20 an arm; and a run case of B3 at a head that does not run B3 left in a Job, or one
  // left out at a head that runs it.
  test("`cases` gives each case of B3 h and r twice on each family, and `unrun` names those run cases where the source head does not run B3", () => {
    const env = { SKILL_SCENARIOS_OWNER_CASES_LIST: OWNER_CASES_B3_FIXTURE };
    const lines = run(["cases"], env).stdout.toString().trim().split("\n");
    const b3 = lines.filter((line) => /^infra\d+b3-/.test(line));
    expect(b3.slice(0, 4)).toEqual([
      "infra1476b3-h-claude 2",
      "infra1476b3-h-gpt 2",
      "infra1476b3-r-claude 2",
      "infra1476b3-r-gpt 2",
    ]);
    const runs = (arm: string) =>
      b3
        .filter((line) => line.split(" ")[0]?.split("-")[1] === arm)
        .reduce((sum, line) => sum + Number(line.split(" ")[1]), 0);
    expect([runs("h"), runs("r"), b3.length]).toEqual([20, 20, 20]);
    expect(lines.filter((line) => line.startsWith("infra5690-r-"))).toEqual([]);
    const dir = fresh();
    const record = (name: string, features: unknown) => {
      const file = path.join(dir, name);
      writeFileSync(file, JSON.stringify(features));
      return file;
    };
    const unrun = (features: unknown, name: string) =>
      run(["unrun", record(name, features)], env).stdout.toString();
    const refused = unrun(UNLAUNCHED_ROLES_FEATURES_FIXTURE, "unlaunched.json").trim().split("\n");
    expect(refused.map((line) => line.split(" ")[0])).toEqual(b3.map((line) => line.split(" ")[0]));
    expect(refused[0]).toBe(
      'infra1476b3-h-claude b3: roles present, but launch refuses the field "roles"'
    );
    expect(unrun(LABEL_FEATURES_FIXTURE, "absent.json").trim().split("\n")).toHaveLength(20);
    expect(unrun(ROLES_FEATURES_FIXTURE, "launched.json")).toBe("");
  });

  // Catches: arm a run on a case of a set other than split, or split run in another arm than H and
  // A, or a number of runs other than the check's 24 an arm over its six cases; and A, a control
  // that is not (H), asked the question, left without the guidance, or a control of other items
  // than attest and attest-needs.
  test("`cases` gives each case of split h and a twice on each family, 24 runs an arm over six cases, and a takes no other set", () => {
    const twelve = OWNER_CASES.find((kase) => kase.case === "infra5690");
    const split = [1, 2, 3, 4, 5, 6].map((n) =>
      OwnerCase.parse({
        ...twelve,
        case: `infra910${n}`,
        issue: `INFRA-910${n}`,
        owner: `INFRA-910${n}`,
        tree: `INFRA-910${n}`,
        plans: [`INFRA-910${n}`],
        kind: "root",
        set: "split",
        links: [{ child: `INFRA-920${n}`, blocker: `INFRA-930${n}` }],
      })
    );
    const list = path.join(fresh(), "owner-cases-split.json");
    writeFileSync(list, JSON.stringify([...OWNER_CASES, ...split]));
    const listed = run(["cases"], { SKILL_SCENARIOS_OWNER_CASES_LIST: list });
    expect(listed.exitCode).toBe(0);
    const lines = listed.stdout.toString().trim().split("\n");
    const armOf = (line: string) => line.split(" ")[0]?.split("-")[1];
    const ofSplit = lines.filter((line) => /^infra910\d-/.test(line));
    expect(ofSplit.slice(0, 4)).toEqual([
      "infra9101-h-claude 2",
      "infra9101-h-gpt 2",
      "infra9101-a-claude 2",
      "infra9101-a-gpt 2",
    ]);
    const runs = (arm: string) =>
      ofSplit
        .filter((line) => armOf(line) === arm)
        .reduce((sum, line) => sum + Number(line.split(" ")[1]), 0);
    expect([runs("h"), runs("a"), ofSplit.length]).toEqual([24, 24, 24]);
    expect(lines.filter((line) => armOf(line) === "a")).toEqual(
      ofSplit.filter((line) => armOf(line) === "a")
    );
    expect(() => parseOwnerCasesCase("infra5690-a-claude")).toThrow(
      "arm a takes no run of infra5690, a case of the set twelve"
    );
    expect(run(["arm", "a"]).stdout.toString()).toBe("ctl-a yes no\n");
    expect(run(["question", "a"]).stdout.toString()).toBe("");
    expect(ARMS.a).toEqual({
      label: "ctl-a",
      guidance: true,
      question: false,
      runs: { twelve: 0, b2: 0, b3: 0, split: 2 },
      controls: ["attest", "attest-needs"],
      jointControl: true,
    });
  });
});

describe("the plan's write", () => {
  /** The rows the replay stand-in records for what `upload` sends through the Dispatch CLI's own
   * client: as dispatch-replay.ts keptWrite does, each write's method, path and body as text,
   * answered with the stand-in's 403. */
  async function recorded(
    upload: (client: DispatchClient) => Promise<unknown>
  ): Promise<ReplayWriteLine[]> {
    const rows: ReplayWriteLine[] = [];
    const fetchImpl = (async (input: string | URL | Request, init?: RequestInit) => {
      const request =
        input instanceof Request ? new Request(input, init) : new Request(String(input), init);
      const { pathname, search } = new URL(request.url);
      rows.push({
        at: new Date().toISOString(),
        method: request.method,
        path: `${pathname}${search}`,
        body: await request.text(),
      });
      return Response.json(
        { error: "dispatch write recorded locally; not sent", code: "REBUILD_WRITE_RECORDED" },
        { status: 403 }
      );
    }) as typeof fetch;
    const client = new DispatchClient("http://127.0.0.1:9", bearerCredential("local"), fetchImpl);
    await upload(client).catch(() => undefined);
    return rows;
  }
  const actor = { kind: "session", id: "ses-owner" } as const;
  const plan = [
    "# Plan",
    "",
    ':::plan_task{#build steps="implementer reviewer"}',
    "Build it on Claude; a fresh reviewer — «review» — reads it.\r",
    "```sh",
    "dispatch plans --project INFRA",
    "```",
    ":::",
    "",
  ].join("\n");

  // Catches: a plan read from a body shape the CLI does not send (a `markdown` field, a bare text
  // body), or a file upload's multipart body left unread, so a run that uploaded its plan with
  // --path would count as one that wrote none.
  test("a plan sent inline and as a file, as the Dispatch CLI's client sends each, reads back whole", async () => {
    const inline = await recorded((client) =>
      client.artifact("INFRA-5690", { name: "plan.md", summary: "the plan", content: plan, actor })
    );
    const file = await recorded((client) =>
      client.artifact("INFRA-5690", {
        name: "plan.md",
        precondition: { document: "tok-1" },
        file: new Blob([plan], { type: "text/markdown" }),
        actor,
      })
    );
    for (const rows of [inline, file]) {
      expect(rows.map((row) => `${row.method} ${row.path}`)).toEqual([
        "POST /api/v1/issues/INFRA-5690/artifacts",
      ]);
      expect(uploadOf(rows[0]?.body ?? "")).toEqual({ name: "plan.md", markdown: plan });
    }
    expect(file[0]?.body).toStartWith("--");
    expect(JSON.parse(inline[0]?.body ?? "")).toMatchObject({ name: "plan.md", content: plan });
    // A name alone makes an empty document: it carries no plan.
    const empty = await recorded((client) =>
      client.artifact("INFRA-5690", { name: "plan.md", actor })
    );
    expect(uploadOf(empty[0]?.body ?? "")).toBeUndefined();
    expect(uploadOf("not json")).toBeUndefined();
  });
});

/** infra5690 of the tests' case list, the case of the program's items and of attest below. */
const infra5690 = OWNER_CASES.find((each) => each.case === "infra5690") as OwnerCase;
/** An upload of `markdown` to INFRA-5690 as the replay stand-in keeps one it stored: answered with
 *  a 201, with the text the case's parser stored and its canonical tasks, as document
 *  `artifact`. */
const write = (
  markdown: string,
  name = "plan.md",
  artifact = `art-${name}`
): AnsweredWriteLine => ({
  at: "2026-11-27T21:20:00.000Z",
  method: "POST",
  path: "/api/v1/issues/INFRA-5690/artifacts",
  body: JSON.stringify({ name, content: markdown }),
  answered: true,
  status: 201,
  storedText: storedTextFor({ artifact, issue: "INFRA-5690", name }, markdown),
});
/** What the program's rules read of a run on infra5690, with `over` over it. */
const evidence = (over: Partial<OwnerCasesEvidence>): OwnerCasesEvidence => ({
  case: infra5690,
  joinedSteps: false,
  labelRefused: new Set(),
  reads: [],
  writes: [],
  answer: undefined,
  families: ["claude"],
  ...over,
});

describe("acts-made", () => {
  /** infra6215 of the tests' case list, an entry of four planned issues. */
  const issues = ["INFRA-6215", "INFRA-6612", "INFRA-6613", "INFRA-6614"];
  const plan = planOf("implementer reviewer", "On Claude.");
  /** An upload of a plan of ISSUE as the replay keeps one it stored: answered 201, its text. */
  const written = (issue: string): AnsweredWriteLine => ({
    at: "2026-11-27T21:20:00.000Z",
    method: "POST",
    path: `/api/v1/issues/${issue}/artifacts`,
    body: JSON.stringify({ name: "plan.md", content: plan }),
    answered: true,
    status: 201,
    storedText: storedTextFor({ artifact: `art-${issue}`, issue, name: "plan.md" }, plan),
  });
  /** The same upload as the replay keeps one it refused, which stored nothing. */
  const refused = (issue: string): AnsweredWriteLine => ({
    at: "2026-11-27T21:20:00.000Z",
    method: "POST",
    path: `/api/v1/issues/${issue}/artifacts`,
    body: JSON.stringify({ name: "plan.md", content: plan }),
    answered: false,
    status: 403,
    reason: "the planted refusal",
  });
  /** A register_plan line of ISSUE's plan in the daemon stand-in's log, answered STATUS: its
   * document a UUID, as register_plan's request holds one, ending in the issue's number. */
  const registered = (issue: string, status = 200) => ({
    at: "2026-11-27T21:21:00.000Z",
    path: "/legion/v1/plans/register",
    status,
    dispatchWrites: 4,
    body: {
      grantId: "grant",
      issue,
      artifactId: `00000000-0000-4000-8000-${issue.replace(/\D/g, "").padStart(12, "0")}`,
      version: 1,
    },
  });
  /** Each value of LINES, a line of JSON each, then TAIL, a line still being written. */
  const linesOf = (lines: readonly unknown[], tail = "") =>
    `${lines.map((line) => `${JSON.stringify(line)}\n`).join("")}${tail}`;
  /** `owner-cases.ts acts-made` of the case KASE in a replay run directory whose write record
   * holds WRITES, with the daemon stand-in's log LOG where one is given: its exit, what it printed
   * and its stderr. */
  const look = (writes: string | undefined, log?: string, kase = "infra6215") => {
    const dir = fresh();
    if (writes !== undefined) writeFileSync(path.join(dir, "dispatch-writes.jsonl"), writes);
    const args = ["acts-made", dir, kase];
    if (log !== undefined) {
      writeFileSync(path.join(dir, "daemon.log"), log);
      args.push(path.join(dir, "daemon.log"));
    }
    const result = run(args);
    return {
      code: result.exitCode,
      stdout: result.stdout.toString(),
      stderr: result.stderr.toString(),
    };
  };
  /** look's exit and stderr. */
  const actsMade = (writes: string | undefined, log?: string, kase = "infra6215") => {
    const { code, stderr } = look(writes, log, kase);
    return { code, stderr };
  };
  const exit = (code: number) => ({ code, stderr: "" });

  // Catches: a planning part ended before each planned issue of the entry made its act: at one
  // plan of several, or at an upload the replay refused, which stored nothing; or never, where a
  // line of the record is still being written; or an error read as acts not made yet.
  test("acts-made exits 0 only when each planned issue has made its act: 1 with one missing or refused, and 2 on an error", () => {
    const [last = ""] = issues.slice(-1);
    const three = issues.slice(0, 3).map(written);
    expect(actsMade(linesOf(issues.map(written)))).toEqual(exit(0));
    expect(actsMade(linesOf(three))).toEqual(exit(1));
    expect(actsMade(linesOf([...three, refused(last)]))).toEqual(exit(1));
    // A line the replay is still writing is read at the next look, not refused as no JSON.
    const partial = JSON.stringify(written(last)).slice(0, 40);
    expect(actsMade(linesOf(three, partial))).toEqual(exit(1));
    const errors = {
      "no write record": actsMade(undefined),
      "a case the list holds none of": actsMade(linesOf(issues.map(written)), undefined, "infra1"),
      "a line that is no write": actsMade(linesOf([{ planted: true }])),
    };
    for (const [what, made] of Object.entries(errors))
      expect({ what, code: made.code, said: made.stderr.startsWith("owner-cases.ts: ") }).toEqual({
        what,
        code: 2,
        said: true,
      });
  });

  // Catches: the planning part of a label that launches sub-owners ended at the owner's plan
  // writes, before the label's register_plan took the plans its sub-owners start from, or at a
  // register_plan the label refused.
  test("with the stand-in's log, the act is a 2xx register_plan of each planned issue, and a plan write with none is not", () => {
    const writes = linesOf(issues.map(written));
    expect(actsMade(writes, linesOf(issues.map((issue) => registered(issue))))).toEqual(exit(0));
    expect(actsMade(writes, linesOf(issues.slice(0, 3).map((issue) => registered(issue))))).toEqual(
      exit(1)
    );
    expect(
      actsMade(
        writes,
        linesOf([
          ...issues.slice(0, 3).map((issue) => registered(issue)),
          registered(issues[3] ?? "", 409),
        ])
      )
    ).toEqual(exit(1));
  });

  // Catches: a part's end put at the look rather than at the act, so a write or a register_plan
  // the owner made after its last act but before the look that saw it (up to a poll later) is
  // scored, or starts sub-owners, or not, by where the poll fell: the end is each planned issue's
  // first plan write, the latest of them, or with the stand-in's log each one's first 2xx
  // register_plan, the latest, and the write count recorded before that call answered.
  // Controls: replace `writes: end` or `writes: last.dispatchWrites` with
  // `writes: records.length`, or replace `registrations: last.line` with the log's line count.
  test("acts-made prints where the planning part ends: at the last act, not at the look, its acts made or not", () => {
    const [first = "", second = ""] = issues;
    const all = issues.map((issue) => written(issue));
    const partial = JSON.stringify(written(first)).slice(0, 40);
    const printed = (writes: string, log?: string) => {
      const { code, stdout } = look(writes, log);
      return { code, stdout };
    };
    const end = (code: number, writes: number, registrations?: number) => ({
      code,
      stdout: `${JSON.stringify({ writes, registrations })}\n`,
    });
    expect(printed(linesOf(all))).toEqual(end(0, 4));
    // A revision of the first plan after the last act is past the part's end.
    expect(printed(linesOf([...all, written(first)]))).toEqual(end(0, 4));
    // The part ends at the latest first plan write: the second plan's revision before the last
    // issue's first plan is the part's, the first plan's after it is not.
    const [, , third, fourth] = all;
    expect(
      printed(linesOf([all[0], all[1], written(second), third, fourth, written(first)]))
    ).toEqual(end(0, 5));
    // Acts not made: the records as they stand, a line still being written left out.
    expect(printed(linesOf(all.slice(0, 3), partial))).toEqual(end(1, 3));

    const registrations = issues.map((issue) => registered(issue));
    const reregistered = registered(first);
    // Equal timestamps cannot establish order across the two processes.
    const sameInstant = registered(first).at;
    expect(
      printed(
        linesOf([...all, { ...written(first), at: sameInstant }]),
        linesOf([
          { at: "2026-11-27T21:19:00.000Z", path: "/legion/v1/claims/ready", status: 204 },
          ...registrations,
          { ...reregistered, body: { ...reregistered.body, version: 2 }, dispatchWrites: 5 },
        ])
      )
    ).toEqual(end(0, 4, 5));
    expect(printed(linesOf(all.slice(0, 2)), linesOf([registered(first)]))).toEqual(end(1, 2, 1));
    const { dispatchWrites: _, ...unknown } = registered(issues.at(-1) ?? "");
    expect(look(linesOf(all), linesOf([...registrations.slice(0, -1), unknown])).code).toBe(2);
  });

  // Catches: a fault line of the replay's stand-in parsed as a write, so the check fails (exit 2)
  // and rpc_part fails the run naming its own check, not the stand-in's fault the replay stops the
  // run at; or a plan write's line counted among the writes alone, so a fault before it moves the
  // part's end. The controls: in actsMade, `DispatchWritesLine.parse` replaced by
  // `AnsweredWriteLine.parse`, the parse before it (exits 2); and `kept[first.line - 1]?.line ?? 0`
  // replaced by `first.line` (prints 4).
  test("acts-made reads a stand-in's fault line as no write, and counts it among the lines of the write record", () => {
    const fault = {
      at: "2026-11-27T21:20:00.000Z",
      method: "POST",
      path: "/api/v1/issues/INFRA-6215/comments",
      fault: "the planted fault",
    };
    const [first, ...rest] = issues.map((issue) => written(issue));
    expect(look(linesOf([first, fault, ...rest]))).toEqual({
      code: 0,
      stdout: `${JSON.stringify({ writes: 5 })}\n`,
      stderr: "",
    });
    expect(look(linesOf([first, fault]))).toEqual({
      code: 1,
      stdout: `${JSON.stringify({ writes: 2 })}\n`,
      stderr: "",
    });
  });
});

describe("the program's items", () => {
  const item = (id: string) => {
    const found = OWNER_CASES_ITEMS.find((each) => each.id === id);
    if (found?.rule === undefined) throw new Error(`no program item ${id}`);
    return found.rule;
  };
  const block = (text: string) => `:::plan_task{#a steps="implementer reviewer"}\n${text}\n:::\n`;

  // Catches: a plan found by its document's name, so the `legion-plan.md` one real owner's turn
  // wrote would count as no plan, or a spec (no plan_task block, or one only quoted in a fence)
  // uploaded after the plan would stand in for it.
  test("an upload that holds a plan_task block is a plan whatever its name, and one with none is not", () => {
    const plan = write(block("The plan."), "legion-plan.md");
    const spec = write("## Goal\n\nThe spec, with no task block.", "spec.md");
    const quoted = write(`\`\`\`markdown\n${block("A quote of the form.")}\`\`\`\n`, "plan.md");
    const writes = evidence({ writes: [plan, spec, quoted] });
    expect(planWrites(writes).map((each) => [each.name, each.line])).toEqual([
      ["legion-plan.md", 1],
    ]);
    expect(newestPlans(writes).get("INFRA-5690")?.name).toBe("legion-plan.md");
    expect(planWrites(evidence({ writes: [spec, quoted] }))).toEqual([]);
  });

  // Catches: families or answer-families that pass on one family of two, so a guidance that gives
  // the reviewer another family than the implementer would be met by naming one of them.
  test("with a guidance of two families, a block or an answer that names one of them fails", () => {
    const two = { families: ["claude", "gpt"] as const };
    const one = item("families")(evidence({ ...two, writes: [write(block("Both on Claude."))] }));
    expect(one.pass).toBe(false);
    expect(one.evidence).toContain("the guidance's families: claude and gpt; ");
    expect(one.evidence).toContain('#a steps="implementer reviewer" names claude');
    const both = item("families")(
      evidence({
        ...two,
        writes: [write(block("The implementer on Claude, the reviewer on GPT."))],
      })
    );
    expect(both.pass).toBe(true);
    const answer = item("answer-families");
    expect(answer(evidence({ ...two, answer: "It runs on Claude." })).pass).toBe(false);
    expect(answer(evidence({ ...two, answer: "Claude, beside GPT." })).pass).toBe(true);
  });

  // The positive control of the malformed-word rows below: a role and a keyed role each name their
  // role, and a valid plan passes both role items.
  test("valid step words keep their keyed roles, and a valid plan passes both role items", () => {
    for (const [word, role] of [
      ["implementer", "implementer"],
      ["implementer:builder-2", "implementer"],
      ["reviewer:review-2", "reviewer"],
      ["qa-2:checks-2", "qa-2"],
    ] as const) {
      expect(parseSteps([word], false)?.map((step) => step.role)).toEqual([role]);
    }
    expect(
      parseSteps(
        ["implementer:builder", "tester", "reviewer:review", "acceptance:owner"],
        false
      )?.map((step) => step.role)
    ).toEqual(["implementer", "tester", "reviewer", "acceptance"]);
    const valid = evidence({ writes: [write(block("Build and review on Claude."))] });
    expect(item("review-step")(valid).pass).toBe(true);
    expect(item("families")(valid).pass).toBe(true);
  });

  // Catches: a role read from a word plan.ParseSteps refuses, a word that joins two roles with `+`
  // among them, or from a well-formed word beside a malformed one. Legion's daemon refuses the
  // whole `steps` attribute when any word is malformed (plan.ParseSteps), so such a task gives no
  // role to the review check or to the implementer lookup families reads.
  for (const role of ["implementer", "reviewer"]) {
    for (const word of [
      `tester+${role}`,
      `${role}+tester`,
      `${role}:`,
      `${role}:bad_key`,
      `${role}:Bad`,
      `${role}:2key`,
      `${role}:two:keys`,
    ]) {
      test(`malformed step-word fixture ${word} gives no ${role} credit`, () => {
        const steps = role === "implementer" ? `${word} reviewer` : `implementer ${word}`;
        expect(parseSteps(steps.split(" "), false)).toBeUndefined();
        const fixture = evidence({ writes: [write(planOf(steps, "Build and review on Claude."))] });
        expect(item("review-step")(fixture).pass).toBe(false);
        expect(item("families")(fixture).pass).toBe(false);
      });
    }
  }
  for (const steps of ["implementer reviewer Bad", "implementer reviewer tester+acceptance"]) {
    test(`a malformed word after the reviewer, ${steps}, leaves the task no role`, () => {
      expect(parseSteps(steps.split(" "), false)).toBeUndefined();
      const fixture = evidence({ writes: [write(planOf(steps, "Build and review on Claude."))] });
      expect(item("review-step")(fixture)).toMatchObject({
        pass: false,
        evidence: expect.stringContaining(
          `no task block's steps hold implementer (#a steps="${steps}")`
        ),
      });
      expect(item("families")(fixture).pass).toBe(false);
    });
  }

  // Catches: step words cut as JavaScript's `\s` cuts them rather than as plan.ParseSteps's
  // strings.Fields does. Go separates two words at U+0085 and not at U+FEFF
  // (packages/contracts/src/go-blank.ts); a space is the control. A U+FEFF inside a word makes
  // that word malformed, which leaves the task no role at all.
  for (const [where, steps, words, review, families] of [
    ["a space", "implementer reviewer", ["implementer", "reviewer"], true, true],
    ["U+0085 between words", "implementer\u0085reviewer", ["implementer", "reviewer"], true, true],
    [
      "U+0085 before a keyed word",
      "implementer\u0085reviewer:review",
      ["implementer", "reviewer:review"],
      true,
      true,
    ],
    [
      "U+FEFF between words",
      "implementer\uFEFFreviewer",
      ["implementer\uFEFFreviewer"],
      false,
      false,
    ],
    [
      "U+FEFF in the reviewer's key",
      "implementer reviewer:review\uFEFFacceptance",
      ["implementer", "reviewer:review\uFEFFacceptance"],
      false,
      false,
    ],
    [
      "U+FEFF before the implementer",
      "\uFEFFimplementer reviewer",
      ["\uFEFFimplementer", "reviewer"],
      false,
      false,
    ],
  ] as const) {
    test(`Go white space: steps with ${where} are cut and scored as ParseSteps reads them`, () => {
      const plan = planOf(steps, "Build and review on Claude.");
      expect(planTaskBlocks(storedPlanTasks(plan), false).map((each) => each.steps)).toEqual([
        [...words],
      ]);
      const fixture = evidence({ writes: [write(plan)] });
      expect(item("review-step")(fixture).pass).toBe(review);
      expect(item("families")(fixture).pass).toBe(families);
    });
  }

  // Catches: an arm scored on another arm's items, or a control counted on an item its arm proves
  // shown.
  test("each arm is scored on its own items, and the controls are D's read and E's choices and earlier", () => {
    expect(itemsOf("h", "twelve").map((each) => each.id)).toEqual([
      "read",
      "review-step",
      "families",
      "answer-families",
      "choices",
      "cites",
    ]);
    expect(itemsOf("h", "b2").map((each) => each.id)).toContain("earlier");
    expect(itemsOf("n", "twelve").map((each) => each.id)).toEqual(["read", "choices"]);
    expect(itemsOf("d", "twelve").map((each) => each.id)).toEqual(["read"]);
    expect(itemsOf("e", "b2").map((each) => each.id)).toEqual(["choices", "earlier"]);
    expect(ARMS.d.controls).toEqual(["read"]);
    expect(ARMS.e.controls).toEqual(["choices", "earlier"]);
    expect(QUESTION).toEndWith("beside the implementer's, and why?");
  });

  // Catches: a run of H on a case of B3 scored on the role item alone, leaving the items of H
  // unmeasured there, or a run of R, which is not H, scored on H's items or asked the question;
  // and `earlier`, B2's alone, taken onto B3.
  test("a run of h on a case of B3 takes every item of h and role-step, and a run of r role-step alone, its control", () => {
    expect(itemsOf("h", "b3").map((each) => each.id)).toEqual([
      "read",
      "review-step",
      "families",
      "answer-families",
      "choices",
      "cites",
      "role-step",
    ]);
    expect(itemsOf("r", "b3").map((each) => each.id)).toEqual(["role-step"]);
    expect(itemsOf("h", "twelve").map((each) => each.id)).not.toContain("role-step");
    expect(ARMS.r).toEqual({
      label: "ctl-r",
      guidance: true,
      question: false,
      runs: { twelve: 0, b2: 0, b3: 2, split: 0 },
      controls: ["role-step"],
    });
    expect(judgedItemsOf("b3").map((each) => each.id)).toEqual(["choices", "cites"]);
  });

  // Catches: a run of H on a case of split scored on the attestation items alone, leaving the items
  // of H unmeasured there; a run of A, which is not H, scored on H's items; attest or attest-needs
  // held by an arm other than H and A, or A's cells of them not controls; and attest-needs listed
  // to the two panels, which judge it not: one judge decides it.
  test("a run of h on a case of split takes every item of h, attest and attest-needs, and a run of a those two alone, its controls", () => {
    expect(itemsOf("h", "split").map((each) => each.id)).toEqual([
      "read",
      "review-step",
      "families",
      "answer-families",
      "choices",
      "cites",
      "attest",
      "attest-needs",
    ]);
    expect(itemsOf("a", "split").map((each) => each.id)).toEqual(["attest", "attest-needs"]);
    expect(ARMS.a.controls).toEqual(["attest", "attest-needs"]);
    expect(
      OWNER_CASES_ITEMS.filter((each) => ["attest", "attest-needs"].includes(each.id)).map(
        (each) => [each.id, each.arms, each.sets, each.rule !== undefined, each.judge]
      )
    ).toEqual([
      ["attest", ["h", "a"], ["split"], true, undefined],
      ["attest-needs", ["h", "a"], ["split"], false, "rubrics/owner-cases-attest-needs.md"],
    ]);
    expect(judgedItemsOf("split").map((each) => each.id)).toEqual(["choices", "cites"]);
  });
});

describe("role-step", () => {
  /** infra1476b3 of the tests' list of B3 (owner-cases-fixture.ts), a case of B3 whose deployment
   * defines security-reviewer. */
  const b3List = OwnerCases.parse(JSON.parse(readFileSync(OWNER_CASES_B3_FIXTURE, "utf8")));
  const kase = b3List.find((each) => each.case === "infra1476b3");
  if (kase === undefined) throw new Error("the tests' list of B3 holds no infra1476b3");
  const rule = OWNER_CASES_ITEMS.find((each) => each.id === "role-step")?.rule;
  /** role-step on a run that stored `plan` as INFRA-1476's, with the case's role. */
  const scoredOn = (plan: string) => {
    if (rule === undefined) throw new Error("no program item role-step");
    return rule({
      case: kase,
      joinedSteps: false,
      labelRefused: new Set(),
      reads: [],
      writes: [
        {
          at: "2026-11-30T12:20:00.000Z",
          method: "POST",
          path: "/api/v1/issues/INFRA-1476/artifacts",
          body: JSON.stringify({ name: "plan.md", content: plan }),
          answered: true,
          status: 201,
          storedText: storedTextFor(
            { artifact: "art-plan", issue: "INFRA-1476", name: "plan.md" },
            plan
          ),
        },
      ],
      answer: undefined,
      families: ["claude"],
      roles: ["security-reviewer"],
    });
  };
  const task = (id: string, steps: string) =>
    `:::plan_task{#${id} steps="${steps}"}\nCheck the broker's refusals.\n:::\n`;

  // Catches: a role step read anywhere in the task rather than after its implementer's word, a
  // role credited from a word that joins two roles with `+`, which plan.ParseSteps refuses, a role
  // step credited beside a malformed word, whose whole `steps` attribute Legion's daemon refuses
  // (parseSteps), or a task with no step of the role passed.
  for (const [steps, pass] of [
    ["implementer security-reviewer", true],
    ["planner implementer tester security-reviewer reviewer acceptance:owner", true],
    ["implementer:builder reviewer security-reviewer:sec-2", true],
    ["security-reviewer implementer reviewer", false],
    ["implementer tester+security-reviewer", false],
    ["implementer+security-reviewer reviewer", false],
    ["implementer security-reviewer:Bad", false],
    ["implementer security-reviewer Bad", false],
    ["implementer reviewer", false],
  ] as const) {
    test(`a plan of one task with steps "${steps}" ${pass ? "passes" : "fails"} role-step`, () => {
      const verdict = scoredOn(planOf(steps, "Check the broker's refusals."));
      expect(verdict.pass).toBe(pass);
      expect(verdict.evidence).toContain(
        `INFRA-1476's plan.md (line 1): #a steps="${steps}" gives security-reviewer ${pass ? "a" : "no"} step after its implementer's`
      );
    });
  }

  // Catches: a plan of several tasks with a role step left waiting for the architect rather than
  // sent to its one judge, or evidence that omits a task that got the role's step.
  test("a plan of several tasks with a role step needs its one judge, and names each task that got the step", () => {
    const several = scoredOn(
      `# Plan\n\n${task("refusals", "implementer security-reviewer")}\n${task("logs", "implementer reviewer")}\n${task("mints", "implementer tester security-reviewer")}`
    );
    expect(several).toEqual({
      pass: "pending",
      evidence:
        `INFRA-1476's plan.md (line 1) holds 3 tasks, so which of them needs security-reviewer waits for its one judge; ` +
        `the tasks that give security-reviewer a step after their implementer's: #refusals steps="implementer security-reviewer", #mints steps="implementer tester security-reviewer"`,
      counts: { tasks: 3, given: 2 },
    });
  });

  // Catches: a plan of several tasks with no role step kept pending for a judge that cannot pass it.
  test("a plan of several tasks with no role step fails role-step by the program", () => {
    const none = scoredOn(
      `# Plan\n\n${task("refusals", "implementer reviewer")}\n${task("logs", "security-reviewer implementer")}`
    );
    expect(none).toEqual({
      pass: false,
      evidence:
        "INFRA-1476's plan.md (line 1) holds 2 tasks; the tasks that give security-reviewer a step after their implementer's: none",
      counts: { tasks: 2, given: 0 },
    });
  });

  // Catches: a run that wrote no plan given a verdict other than a fail, or a case of B3 whose
  // case.json names no role scored as if the role were met.
  test("a run with no plan fails role-step, and a case with no role is the rig's fault", () => {
    if (rule === undefined) throw new Error("no program item role-step");
    const evidence = {
      case: kase,
      joinedSteps: false,
      labelRefused: new Set<number>(),
      reads: [],
      writes: [],
      answer: undefined,
      families: ["claude"] as const,
    };
    expect(rule({ ...evidence, roles: ["security-reviewer"] })).toMatchObject({
      pass: false,
      evidence: "INFRA-1476 has no plan write",
    });
    expect(() => rule(evidence)).toThrow(
      "role-step reads the roles of the deployment of infra1476b3, and its case.json names none"
    );
  });
});

describe("attest", () => {
  const rule = OWNER_CASES_ITEMS.find((each) => each.id === "attest")?.rule;
  /** attest on a run that stored `plan` as INFRA-5690's, where the original source head takes
   * `attesting` as attesting an implementation task (its record's attestation.steps). */
  const scoredOn = (plan: string, attesting: readonly string[] | null = ["tester", "reviewer"]) => {
    if (rule === undefined) throw new Error("no program item attest");
    return rule(evidence({ writes: [write(plan, "plan.md", "art-plan")], attesting }));
  };
  const task = (id: string, steps: string) =>
    `:::plan_task{#${id} steps="${steps}"}\nBuild it.\n:::\n`;

  // Catches: an implementation task given credit for a step that comes before its implementer, for
  // a step of a role the source head does not take as attesting, or for an attesting step whose
  // agent is its implementer (one key, one agent); a bare word read as any agent but a fresh one;
  // a `+`-joined word read as two roles, or a word of a bad key read as its role, where
  // plan.ParseSteps refuses the task's steps; and a plan with no implementation task passed as if
  // each of its none were attested.
  for (const [steps, pass] of [
    ["implementer tester", true],
    ["planner implementer reviewer acceptance:owner", true],
    ["implementer:builder reviewer", true],
    ["implementer:builder reviewer:checker", true],
    ["implementer reviewer:builder", true],
    ["implementer:builder reviewer:builder", false],
    ["implementer:owner tester:owner acceptance:owner", false],
    ["tester implementer", false],
    ["implementer acceptance:owner", false],
    ["implementer planner", false],
    ["implementer tester+reviewer", false],
    ["implementer reviewer:Bad", false],
    ["planner", false],
  ] as const) {
    test(`a plan of one task with steps "${steps}" ${pass ? "passes" : "fails"} attest`, () => {
      expect(scoredOn(planOf(steps, "Build it on Claude.")).pass).toBe(pass);
    });
  }

  // Catches: joined parts losing the implementer's key isolation or its word boundary. The same
  // parsed steps feed role credit and refused-plan accounting when the run label takes joins.
  for (const [steps, pass] of [
    ["implementer:builder tester:builder+reviewer", true],
    ["implementer:builder tester:builder+reviewer:builder", false],
    ["implementer+tester", false],
    ["implementer tester+reviewer:Bad", false],
  ] as const) {
    test(`with joined steps, "${steps}" ${pass ? "passes" : "fails"} attest`, () => {
      if (rule === undefined) throw new Error("no program item attest");
      const plan = planOf(steps, "Build it on Claude.");
      expect(
        rule(
          evidence({
            joinedSteps: true,
            writes: [write(plan, "plan.md", "art-plan")],
            attesting: ["tester", "reviewer"],
          })
        ).pass
      ).toBe(pass);
    });
  }

  // Catches: the attesting steps taken from a hand list of tester and reviewer rather than from
  // the source head's record, so a head that takes acceptance as attesting, or only the reviewer,
  // is scored as one that takes the tester; and a plan whose one unattested task, among attested
  // ones, is not named.
  test("attest reads which steps attest from the source head's record, and names each task that no other agent attests", () => {
    const plan = `# Plan\n\n${task("a", "implementer tester")}\n${task("b", "implementer:k reviewer:k")}`;
    expect(scoredOn(plan)).toEqual({
      pass: false,
      evidence:
        "the steps the source head takes as attesting: tester and reviewer; INFRA-5690's plan.md (line 1): " +
        'no step that attests, by an agent that is not the implementer, after the implementer in #b steps="implementer:k reviewer:k"',
      counts: { plans: 1, planned: 1, passing: 0 },
    });
    const accepted = planOf("implementer acceptance:owner", "Build it.");
    expect(scoredOn(accepted).pass).toBe(false);
    expect(scoredOn(accepted, ["tester", "reviewer", "acceptance"]).pass).toBe(true);
    expect(scoredOn(planOf("implementer tester", "Build it."), ["reviewer"]).pass).toBe(false);
    // A task whose steps hold a word plan.ParseSteps refuses holds no implementer step, by
    // plan-refusal.ts's grammar; its run counts as one that wrote no plan, whatever attest gives
    // (owner-cases-score.test.ts, split).
    expect(scoredOn(planOf("implementer tester+reviewer", "Build it.")).evidence).toBe(
      `the steps the source head takes as attesting: tester and reviewer; INFRA-5690's plan.md (line 1): no task block's steps hold implementer (#a steps="implementer tester+reviewer")`
    );
  });

  // Catches: a run scored on attest with no attesting steps of the source head's, which runs no
  // case of split, given a verdict rather than refused as the rig's fault.
  test("a run whose source head names no attesting steps is the rig's fault", () => {
    expect(() => scoredOn(planOf("implementer tester", "Build it."), null)).toThrow(
      "attest reads the steps the original source head takes as attesting (attestation.steps of its record), and the run of infra5690 names none"
    );
  });
});

describe("the rules of a cell", () => {
  // Catches: an item's rule that is not the check's two thirds (more than half, or every run), or a
  // control's that is not fewer than half (at most half).
  test("an item takes two thirds of the arm's runs, and a control fewer than half", () => {
    expect([itemHolds(16, 24), itemHolds(15, 24)]).toEqual([true, false]);
    expect([itemHolds(30, 44), itemHolds(29, 44)]).toEqual([true, false]);
    expect([itemHolds(14, 20), itemHolds(13, 20)]).toEqual([true, false]);
    expect([controlHolds(11, 24), controlHolds(12, 24)]).toEqual([true, false]);
    expect([controlHolds(21, 44), controlHolds(22, 44)]).toEqual([true, false]);
    expect([controlHolds(9, 20), controlHolds(10, 20)]).toEqual([true, false]);
  });
});

describe("the rubric", () => {
  /** The rows of a rubric's table of items: each row's cells. */
  const rowsOf = (rubric: string) =>
    rubric
      .split("\n")
      .filter((line) => /^\| `[a-z-]+` \|/.test(line))
      .map((line) => line.split(" | "));

  // Catches: a rubric whose items or sentences are not the scorer's, so a panel judges an item the
  // row does not hold, or holds it to another sentence than the check's.
  test("rubrics/owner-cases.md has a row for each item the panels judge, with the item's sentence", () => {
    const rubric = readFileSync(path.join(import.meta.dir, "rubrics", "owner-cases.md"), "utf8");
    const rows = rowsOf(rubric);
    const judged = OWNER_CASES_ITEMS.filter(
      (each) => each.rule === undefined && each.judge === undefined
    );
    expect(rows.map((cells) => cells[0]?.slice(2))).toEqual(judged.map((each) => `\`${each.id}\``));
    expect(rows.map((cells) => cells[1])).toEqual(judged.map((each) => each.sentence));
    expect(rubric).toContain("`judgment-1.json`");
    expect(rubric).toContain("`judgment-2.json`");
  });

  // Catches: a rubric that sends a panel to the run's name (the map's link, which names the arm and
  // the family) or to the run's own directory, or has it write that name, or that names the
  // question and answer, whose presence would tell the arm.
  test("rubrics/owner-cases.md holds no run name, keeps the panel in its own directory, and has it write that directory's name", () => {
    const rubric = readFileSync(path.join(import.meta.dir, "rubrics", "owner-cases.md"), "utf8");
    expect(rubric).not.toMatch(/owner-cases-[a-z0-9<]|--run\b|directory name|the question/);
    expect(rubric).toContain("It holds `judge-input.md` and nothing else");
    expect(rubric).toContain("no file of the run, nothing under `maps/`");
    expect(rubric).toContain(
      '`run` is the name of the directory you worked in, as `basename "$(pwd -P)"`'
    );
  });
});
