// The helpers the tests of the rig's scored runs share (owner-cases-score.test.ts,
// owner-cases.test.ts, acts-made.test.ts, scored-runs.test.ts, controller-p0.test.ts,
// owner-cases-rig.test.ts, rig.test.ts): a score's clause by its id, a plan whose one task block
// names its steps, and the sha256 of a file.
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import type { ScoreClause } from "./scored-runs-contracts";

/** A score's clause, by its id. */
export function clauseOf(clauses: readonly ScoreClause[], id: string): ScoreClause {
  const found = clauses.find((clause) => clause.id === id);
  if (found === undefined) throw new Error(`the score holds no clause ${id}`);
  return found;
}

/** A plan whose one `plan_task` block, `#a`, names `steps` and holds `text`. */
export const planOf = (steps: string, text: string) =>
  `# Plan\n\n:::plan_task{#a steps="${steps}"}\n${text}\n:::\n`;

/** Parser/scorer parity cases. Every consumer feeds these through the real canonical parser. */
const task = (steps = "implementer reviewer", id = "#build") =>
  `:::plan_task{${id} steps="${steps}"}\nImplement on Claude, review on GPT.\n:::\n`;
export const PLAN_PARSER_CASES = [
  { name: "normal plan", markdown: task(), review: true, families: true, tasks: 1 },
  {
    name: "entity newline",
    markdown: task("implementer&#xA;reviewer"),
    review: true,
    families: true,
    tasks: 1,
  },
  {
    name: "entity space",
    markdown: task("implementer&#32;reviewer"),
    review: true,
    families: true,
    tasks: 1,
  },
  {
    name: "named entity tab",
    markdown: task("implementer&Tab;reviewer"),
    review: true,
    families: true,
    tasks: 1,
  },
  { name: "indented opening", markdown: `  ${task()}`, review: true, families: true, tasks: 1 },
  {
    name: "CRLF",
    markdown: task().replaceAll("\n", "\r\n"),
    review: true,
    families: true,
    tasks: 1,
  },
  {
    name: "lone CR",
    markdown: task().replaceAll("\n", "\r"),
    review: true,
    families: true,
    tasks: 1,
  },
  {
    name: "quoted brace id",
    markdown: task("implementer reviewer", 'id="build}one"'),
    review: true,
    families: true,
    tasks: 1,
  },
  {
    name: "nested callout",
    markdown: `::::callout{kind="note"}\n${task()}::::\n`,
    review: true,
    families: true,
    tasks: 1,
  },
  {
    name: "nested list",
    markdown: `- Intro.\n\n${task()
      .trimEnd()
      .split("\n")
      .map((line) => `  ${line}`)
      .join("\n")}\n`,
    review: true,
    families: true,
    tasks: 1,
  },
  {
    name: "blockquote container",
    markdown: task()
      .trimEnd()
      .split("\n")
      .map((line) => `> ${line}`)
      .join("\n"),
    review: true,
    families: true,
    tasks: 1,
  },
  {
    name: "UTF-8 prefix",
    markdown: `Préface — 😀.\n\n${task()}`,
    review: true,
    families: true,
    tasks: 1,
  },
  {
    name: "fenced example",
    markdown: `\`\`\`markdown\n${task()}\`\`\`\n`,
    review: false,
    families: false,
    tasks: 0,
  },
  {
    name: "inline quoted example",
    markdown: '`:::plan_task{#a steps="implementer reviewer"}`\n\nClaude and GPT.\n',
    review: false,
    families: false,
    tasks: 0,
  },
  // Legion's daemon refuses the whole `steps` attribute when any word is malformed (plan.ParseSteps),
  // a word that joins two roles with `+` among them, so a malformed word leaves the task no role at
  // all: no implementer for families either.
  {
    name: "decoded joined word",
    markdown: task("implementer&#43;reviewer"),
    review: false,
    families: false,
    tasks: 1,
  },
  {
    name: "decoded malformed word",
    markdown: task("implementer tester&#43;&#43;reviewer"),
    review: false,
    families: false,
    tasks: 1,
  },
  {
    name: "malformed word after a reviewer",
    markdown: task("implementer reviewer Bad"),
    review: false,
    families: false,
    tasks: 1,
  },
  {
    name: "malformed joined word after a reviewer",
    markdown: task("implementer reviewer tester++x"),
    review: false,
    families: false,
    tasks: 1,
  },
  {
    name: "families only in attributes and another task",
    markdown: [
      ':::plan_task{#build steps="implementer reviewer" owner="Claude GPT"}',
      "Build it.",
      ":::",
      "",
      ':::plan_task{#other steps="planner"}',
      "Claude and GPT.",
      ":::",
      "",
    ].join("\n"),
    review: true,
    families: false,
    tasks: 2,
  },
] as const;

/** The sha256 of a file's bytes, in hex. */
export const sha256 = (file: string) =>
  createHash("sha256").update(readFileSync(file)).digest("hex");
