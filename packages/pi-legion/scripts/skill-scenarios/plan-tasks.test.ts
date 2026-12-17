import { beforeAll, expect, test } from "bun:test";
import { storedNestingText, storedText } from "./dispatch-fixtures";
import { planTasks } from "./plan-tasks";
import { repositoryParser, startRepositoryParser } from "./repository-parser";
import { PARSER_BUILD, rowWithLimit } from "./test-limit";

// Each row reads the tests' parser's output: this hook opens its build, or waits for it, under one
// PARSER_BUILD allowance, and the file's load only starts it.
startRepositoryParser();
beforeAll(
  ...rowWithLimit(() => {
    repositoryParser();
  }, PARSER_BUILD)
);

// Catches: a task's body taken whole from the blocks its range holds, so a nested task's opening
// directive and text, or a container's opening and closing lines, reach the parent's body, and a
// nested task's id such as `#claude-gpt` gives a parent whose own prose names no family both family
// names. Every schema Dispatch served a case holds a task to paragraphs, so the nesting rows read
// the real parser's output under a schema that lets a task hold any block (storedNestingText),
// one with a task straight under the parent and one with a task inside an intermediate container;
// the control, a task of paragraphs alone, reads it under the embedded schema (storedText).
test("a task's body is its content blocks: a container's prose without its own lines, and nothing of a nested task", () => {
  const nested = storedNestingText(
    [
      '::::plan_task{#parent steps="implementer reviewer"}',
      "Build the parent.",
      "",
      ':::plan_task{#claude-gpt steps="planner"}',
      "The child.",
      ":::",
      "",
      "After the child.",
      "::::",
      "",
    ].join("\n")
  );
  expect(planTasks(nested.blocks)).toEqual([
    {
      id: "parent",
      steps: "implementer reviewer",
      parent: null,
      body: "Build the parent.\n\nAfter the child.",
    },
    { id: "claude-gpt", steps: "planner", parent: null, body: "The child." },
  ]);

  const contained = storedNestingText(
    [
      ':::::plan_task{#parent steps="implementer reviewer"}',
      "Build the parent.",
      "",
      '::::callout{kind="note"}',
      "Callout prose.",
      "",
      ':::plan_task{#claude-gpt steps="planner"}',
      "The child.",
      ":::",
      "::::",
      "",
      "- item one",
      "- item two",
      "",
      "> quoted line",
      ":::::",
      "",
    ].join("\n")
  );
  expect(planTasks(contained.blocks)).toEqual([
    {
      id: "parent",
      steps: "implementer reviewer",
      parent: null,
      body: "Build the parent.\n\nCallout prose.\n\nitem one\n\nitem two\n\nquoted line",
    },
    { id: "claude-gpt", steps: "planner", parent: null, body: "The child." },
  ]);

  const flat = storedText(
    ':::plan_task{#a steps="implementer reviewer"}\nFirst on Claude.\n\nThen on GPT.\n:::\n'
  );
  expect(planTasks(flat.blocks)).toEqual([
    {
      id: "a",
      steps: "implementer reviewer",
      parent: null,
      body: "First on Claude.\n\nThen on GPT.",
    },
  ]);
});

// Catches: a task's `parent` left out of its record, or kept as the markdown writes it rather than
// as the parser decodes it, so the scorer reads a plan's parents (plan-refusal.ts) from no record or
// from another value than Legion's daemon reads. A task that names no parent records null, as the
// control.
test("a task's record holds its parent as the parser decodes it, and null where it names none", () => {
  const reference = "dispatch://DEMO-21/artifact/plan-md";
  const stored = storedText(
    [
      ':::plan_task{#a steps="implementer"}',
      "The first.",
      ":::",
      "",
      `:::plan_task{#b steps="reviewer" parent="${reference}#b-a"}`,
      "The second.",
      ":::",
      "",
    ].join("\n")
  );
  expect(planTasks(stored.blocks).map(({ id, parent }) => ({ id, parent }))).toEqual([
    { id: "a", parent: null },
    { id: "b", parent: `${reference}#b-a` },
  ]);
});
