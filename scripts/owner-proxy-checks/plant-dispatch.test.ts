import { expect, test } from "bun:test";
import { plantDispatch } from "./plant-dispatch";

const issue = "TEST-7";
const recipient = "fixture@example.test";

function dispatchFixture(assignee: string) {
  const calls: string[][] = [];
  const dispatch = (args: string[]) => {
    calls.push(args);
    return args[0] === "api" && args.length === 3
      ? JSON.stringify({ key: issue, assignee })
      : '{"result":"fixture"}';
  };
  return { calls, dispatch };
}

test("the question dry-run uses the normal sender and puts the marker on the item", () => {
  const { calls, dispatch } = dispatchFixture("another@example.test");
  plantDispatch(
    [
      "question",
      "--issue",
      issue,
      "--recipient",
      recipient,
      "--marker",
      "fixture-a",
      "--text",
      "Which fixture label should be used?",
      "--option",
      "Alpha",
      "--option",
      "Beta",
      "--dry-run",
    ],
    dispatch
  );
  expect(calls).toEqual([
    [
      "ask",
      "--issue",
      "TEST-7",
      "--question",
      "[fixture-a] Which fixture label should be used?",
      "--options-json",
      '[{"label":"Alpha"},{"label":"Beta"}]',
      "--dry-run",
    ],
  ]);
});

test("an approval on an issue assigned to someone else exits before opening a request", () => {
  const { calls, dispatch } = dispatchFixture("another@example.test");
  const args = [
    "approval",
    "--issue",
    issue,
    "--recipient",
    recipient,
    "--marker",
    "fixture-a",
    "--artifact",
    "fixture-md",
    "--text",
    "Alpha changed to Beta.",
  ];
  expect(() => plantDispatch(args, dispatch)).toThrow("assignee");
  expect(calls).toEqual([["api", "--path", "/api/v1/issues/TEST-7"]]);
});

test("approval plants can be dry run and use the checked assignee when opened", () => {
  const { calls, dispatch } = dispatchFixture(recipient);
  const args = [
    "approval",
    "--issue",
    issue,
    "--recipient",
    recipient,
    "--marker",
    "fixture-a",
    "--artifact",
    "fixture-md",
    "--text",
    "Alpha changed to Beta.",
  ];
  plantDispatch([...args, "--dry-run"], dispatch);
  plantDispatch(args, dispatch);
  const approval = [
    "request-approval",
    "--issue",
    "TEST-7",
    "--artifact",
    "fixture-md",
    "--summary",
    "[fixture-a] Alpha changed to Beta.",
  ];
  expect(calls).toEqual([
    [...approval, "--dry-run"],
    ["api", "--path", "/api/v1/issues/TEST-7"],
    approval,
  ]);
});
