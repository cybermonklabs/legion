import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { storedPlanTasks } from "./dispatch-fixtures";
import {
  ARMS,
  controlHolds,
  itemHolds,
  itemsOf,
  newestPlans,
  OWNER_CASES_ITEMS,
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
import { planTaskBlocks, rolesOf } from "./owner-walk";
import { OWNER_CASES, runFields } from "./run-names";
import { planOf } from "./scored-run-fixtures";
import { SCRIPT_RUN } from "./test-limit";

const script = path.join(import.meta.dir, "owner-cases.ts");
/** The scenario's own case list, worlds/owner-cases/cases.json: every other row takes the tests'
 * list (owner-cases-fixture.ts, packages/pi-legion/.env.test) through OWNER_CASES. */
const SCENARIO_CASES = OwnerCases.parse(
  JSON.parse(readFileSync(path.join(import.meta.dir, "worlds/owner-cases/cases.json"), "utf8"))
);
const run = (...args: string[]) =>
  spawnWithin(
    { ...SCRIPT_RUN, part: `owner-cases.ts ${args.join(" ")}` },
    [process.execPath, script, ...args],
    { env: process.env }
  );

describe("the cases", () => {
  // Catches: a case list that does not parse, a case missing from or doubled in a set, or a B2
  // case put in the twelve. Which cases the list holds is the draw's, so a new draw changes no row.
  test("cases.json holds the twelve owners' planning turns, six roots and six children, and five B2 cases", () => {
    const twelve = SCENARIO_CASES.filter((kase) => kase.set === "twelve");
    expect(twelve).toHaveLength(12);
    expect(twelve.filter((kase) => kase.kind === "root")).toHaveLength(6);
    expect(twelve.filter((kase) => kase.kind === "child")).toHaveLength(6);
    expect(SCENARIO_CASES.filter((kase) => kase.set === "b2")).toHaveLength(5);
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
    const listed = run("cases");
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

  // Catches: the question asked of an arm the check asks none, or a question reworded from the
  // check's.
  test("`question` prints the check's question for h and n, and nothing for d and e", () => {
    for (const arm of ["h", "n"]) {
      const asked = run("question", arm);
      expect(asked.exitCode).toBe(0);
      expect(asked.stdout.toString()).toBe(
        "On which model family does the review step of the first implementation task run, beside the implementer's, and why?\n"
      );
    }
    for (const arm of ["d", "e"]) {
      const none = run("question", arm);
      expect(none.exitCode).toBe(0);
      expect(none.stdout.toString()).toBe("");
    }
    const unknown = run("question", "x");
    expect(unknown.exitCode).toBe(1);
    expect(unknown.stderr.toString()).toContain('"x" is no arm; the arms are h, n, d, e');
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

describe("the program's items", () => {
  const kase = OWNER_CASES.find((each) => each.case === "infra5690") as OwnerCase;
  const item = (id: string) => {
    const found = OWNER_CASES_ITEMS.find((each) => each.id === id);
    if (found?.rule === undefined) throw new Error(`no program item ${id}`);
    return found.rule;
  };
  /** An upload of `markdown` as the replay stand-in keeps one it stored: answered with a 201. */
  const write = (markdown: string, name = "plan.md"): AnsweredWriteLine => ({
    at: "2026-11-27T21:20:00.000Z",
    method: "POST",
    path: "/api/v1/issues/INFRA-5690/artifacts",
    body: JSON.stringify({ name, content: markdown }),
    answered: true,
    status: 201,
    planTasks: storedPlanTasks(markdown).length === 0 ? undefined : storedPlanTasks(markdown),
  });
  const evidence = (over: Partial<OwnerCasesEvidence>): OwnerCasesEvidence => ({
    case: kase,
    reads: [],
    writes: [],
    answer: undefined,
    families: ["claude"],
    ...over,
  });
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

  // The positive control of the malformed-word rows below: valid joined and keyed words keep their
  // roles, and a valid plan passes both role items.
  test("valid step words keep their joined and keyed roles, and a valid plan passes both role items", () => {
    for (const [word, roles] of [
      ["implementer", ["implementer"]],
      ["implementer:builder-2", ["implementer"]],
      ["planner+implementer", ["planner", "implementer"]],
      ["tester:checks+reviewer:review-2", ["tester", "reviewer"]],
      ["qa-2:checks-2+reviewer", ["qa-2", "reviewer"]],
    ] as const) {
      expect(rolesOf(word)).toEqual([...roles]);
    }
    const valid = evidence({ writes: [write(block("Build and review on Claude."))] });
    expect(item("review-step")(valid).pass).toBe(true);
    expect(item("families")(valid).pass).toBe(true);
  });

  // Catches: a role read from a valid-looking part of a malformed word (an empty part, a bad key or
  // a bad sibling role). Such a word gives no role to the review check or the implementer-family
  // lookup.
  for (const role of ["implementer", "reviewer"]) {
    for (const word of [
      `+${role}`,
      `tester++${role}`,
      `tester+${role}+`,
      `tester:+${role}`,
      `tester:bad_key+${role}`,
      `tester:Bad+${role}`,
      `tester:2key+${role}`,
      `tester:two:keys+${role}`,
      `Tester+${role}`,
      `test_er+${role}`,
      `2tester+${role}`,
      `tést+${role}`,
      `${role}:`,
      `${role}:bad_key`,
      `${role}:two:keys`,
    ]) {
      test(`malformed step-word fixture ${word} gives no ${role} credit`, () => {
        expect(rolesOf(word)).toEqual([]);
        const steps = role === "implementer" ? `${word} reviewer` : `implementer ${word}`;
        const fixture = evidence({ writes: [write(planOf(steps, "Build and review on Claude."))] });
        expect(item("review-step")(fixture).pass).toBe(false);
        expect(item("families")(fixture).pass).toBe(role !== "implementer");
      });
    }
  }

  // Catches: step words cut as JavaScript's `\s` cuts them rather than as plan.ParseSteps's
  // strings.Fields does. Go separates two words at U+0085 and not at U+FEFF
  // (packages/contracts/src/go-blank.ts); a space is the control. The last two U+FEFF rows split
  // the items: only the implementer's word decides families.
  for (const [where, steps, words, review, families] of [
    ["a space", "implementer reviewer", ["implementer", "reviewer"], true, true],
    ["U+0085 between words", "implementer\u0085reviewer", ["implementer", "reviewer"], true, true],
    [
      "U+0085 before a joined word",
      "implementer\u0085tester+reviewer",
      ["implementer", "tester+reviewer"],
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
      "U+FEFF in the reviewer's joined word",
      "implementer tester+\uFEFFreviewer",
      ["implementer", "tester+\uFEFFreviewer"],
      false,
      true,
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
      expect(planTaskBlocks(storedPlanTasks(plan)).map((each) => each.steps)).toEqual([[...words]]);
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
  // Catches: a rubric whose items or sentences are not the scorer's, so a panel judges an item the
  // row does not hold, or holds it to another sentence than the check's.
  test("rubrics/owner-cases.md has a row for each judged item, with the item's sentence", () => {
    const rubric = readFileSync(path.join(import.meta.dir, "rubrics", "owner-cases.md"), "utf8");
    const rows = rubric
      .split("\n")
      .filter((line) => /^\| `[a-z-]+` \|/.test(line))
      .map((line) => line.split(" | "));
    const judged = OWNER_CASES_ITEMS.filter((each) => each.rule === undefined);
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
