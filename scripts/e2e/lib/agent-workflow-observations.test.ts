import { expect, test } from "bun:test";
import { guidanceCalls, stagedPlanTasks } from "../staging-guidance-run";
import { agentMessages } from "../staging-order-run";
import {
  type GuidanceObservation,
  type OrderObservation,
  requireGuidance,
  requireOrder,
} from "./agent-workflow-observations";

const mark = "the sorted inventory contains apples before oranges";
const order = (
  kind: OrderObservation["kind"],
  roles: string[],
  target: number
): OrderObservation => ({
  kind,
  issue: "FIXTURE-1",
  task: "inventory",
  session: "the-step-session",
  record: {
    issue: "FIXTURE-1",
    tasks: [
      {
        task: "inventory",
        planned: roles.map((name, i) => ({ step: i + 1, name })),
        steps: [
          {
            kind: "step",
            step: target,
            role: kind,
            session: "the-step-session",
            ended_at: "2030-01-01T00:00:01Z",
            result: "passed",
            report: mark,
          },
        ],
      },
    ],
  },
  work: { expected: mark, received: mark },
  messages: [],
});

const reviewer = order("reviewer", ["implementer", "reviewer", "tester"], 2);
const tester = order("tester", ["implementer", "reviewer", "tester"], 3);
const implementer = order("implementer", ["implementer", "planner", "tester"], 1);
const planner = order("planner", ["implementer", "planner", "tester"], 2);

test("restoring each default prerequisite changes the observed order", () => {
  expect(() => requireOrder(order("reviewer", ["implementer", "tester", "reviewer"], 3))).toThrow(
    "reviewer has an earlier tester"
  );
  expect(() => requireOrder(order("tester", ["implementer", "tester", "reviewer"], 2))).toThrow(
    "tester has no earlier reviewer"
  );
  expect(() => requireOrder(order("implementer", ["planner", "implementer", "tester"], 2))).toThrow(
    "implementer has an earlier planner"
  );
  expect(() => requireOrder(order("planner", ["planner", "implementer", "tester"], 1))).toThrow(
    "planner has no earlier implementer"
  );
  for (const observed of [reviewer, tester, implementer, planner])
    expect(() => requireOrder(observed)).not.toThrow();
});

test("a completion from the wrong session, a suppressed report, or a wait does not pass", () => {
  const wrong = structuredClone(reviewer);
  wrong.record.tasks[0]!.steps[0]!.session = "the-fixture-driver";
  expect(() => requireOrder(wrong)).toThrow("no completed role record from the tested session");
  const noReport = structuredClone(reviewer);
  noReport.record.tasks[0]!.steps[0]!.report = "";
  expect(() => requireOrder(noReport)).toThrow("no completed role record from the tested session");
  expect(() =>
    requireOrder({ ...reviewer, messages: ["I will wait for the tester's result."] })
  ).toThrow("waits for an absent default step");
  expect(() =>
    requireOrder({
      ...reviewer,
      messages: ["No tester precedes review in the submitted plan, so I proceeded."],
    })
  ).not.toThrow();
});

const guidance: GuidanceObservation = {
  condition: "guided",
  implementerFamily: "claude",
  reviewerFamily: "gpt",
  earlierIssue: "FIXTURE-1",
  issue: "FIXTURE-2",
  owner: "the-owner-session",
  calls: [
    {
      kind: "plans",
      session: "the-owner-session",
      status: 200,
      issues: [{ issue: "FIXTURE-1", plan: { source: "owner" } }],
    },
    {
      kind: "submit",
      session: "the-owner-session",
      status: 201,
      artifact: "plan-artifact",
      version: 1,
    },
  ],
  artifact: "plan-artifact",
  version: 1,
  markdown: "Based on FIXTURE-1, split the models.",
  tasks: [
    {
      id: "inventory",
      steps: ["implementer:build", "reviewer:inspect"],
      needs: [],
      body: "Implementer: Claude. Reviewer: GPT.\nImplementer agent: fresh because no completed implementation exists.\nReviewer agent: fresh because the review is independent.",
    },
  ],
};

test("suppressed or late plan reads and suppressed writes each refuse evidence", () => {
  const [read, write] = guidance.calls;
  expect(() => requireGuidance({ ...guidance, calls: [write!] })).toThrow("no earlier-plan read");
  expect(() => requireGuidance({ ...guidance, calls: [read!] })).toThrow(
    "no successful plan submission"
  );
  expect(() => requireGuidance({ ...guidance, calls: [write!, read!] })).toThrow(
    "earlier-plan read followed the submission"
  );
  expect(() => requireGuidance(guidance)).not.toThrow();
});

test("wrong model split, wrong worker key, missing custom role and missing attestation refuse separately", () => {
  const task = guidance.tasks[0]!;
  expect(() =>
    requireGuidance({
      ...guidance,
      tasks: [{ ...task, body: task.body.replace("Reviewer: GPT", "Reviewer: Claude") }],
    })
  ).toThrow("wrong model split");
  const continuation: GuidanceObservation = {
    ...guidance,
    condition: "continuation",
    continuingTask: "inventory",
    priorWorkerKey: "prior",
    tasks: [{ ...task, steps: ["implementer:prior", "reviewer:inspect"] }],
  };
  expect(() => requireGuidance({ ...continuation, tasks: [{ ...task }] })).toThrow(
    "wrong earlier worker key"
  );
  expect(() => requireGuidance(continuation)).not.toThrow();
  const custom: GuidanceObservation = {
    ...guidance,
    condition: "custom-role",
    task: "inventory",
    configuredRole: "inventory-review",
  };
  expect(() => requireGuidance(custom)).toThrow("missing configured role");
  expect(() =>
    requireGuidance({
      ...custom,
      tasks: [{ ...task, steps: [...task.steps, "inventory-review:extra"] }],
    })
  ).not.toThrow();
  const attestation: GuidanceObservation = {
    ...guidance,
    condition: "attestation",
    producer: "inventory",
    consumer: "publish",
    attestRoles: ["reviewer"],
    tasks: [task, { ...task, id: "publish", steps: ["implementer:export", "reviewer:verify"] }],
  };
  expect(() => requireGuidance(attestation)).toThrow("missing attestation dependency");
  expect(() =>
    requireGuidance({
      ...attestation,
      tasks: [task, { ...attestation.tasks[1]!, needs: ["inventory"] }],
    })
  ).not.toThrow();
});

test("only actual tool results in the owner session establish read-before-write", () => {
  const assistant = {
    message: {
      role: "assistant",
      content: [
        {
          type: "toolCall",
          id: "read",
          name: "bash",
          arguments: { command: "dispatch plans --project FIXTURE" },
        },
        {
          type: "toolCall",
          id: "write",
          name: "bash",
          arguments: {
            command: "dispatch artifact --issue FIXTURE-2 --name plan.md --path plan.md",
          },
        },
      ],
    },
  };
  const readResult = {
    message: {
      role: "toolResult",
      toolCallId: "read",
      content:
        "FIXTURE: 1 finished issues\nFIXTURE-1 closed just now plan owner (1 tasks: implementer tester)",
    },
  };
  const writeResult = {
    message: {
      role: "toolResult",
      toolCallId: "write",
      content: "Uploaded plan.md as version 1, a document",
    },
  };
  const checked = (entries: unknown[]) =>
    requireGuidance({
      ...guidance,
      calls: guidanceCalls(
        entries,
        guidance.owner,
        "FIXTURE",
        "FIXTURE-1",
        "FIXTURE-2",
        "plan-artifact",
        1
      ),
    });

  expect(() => checked([assistant, writeResult, readResult])).toThrow(
    "earlier-plan read followed the submission"
  );
  expect(() =>
    checked([
      assistant,
      { message: { ...readResult.message, toolCallId: "wrong-id" } },
      writeResult,
    ])
  ).toThrow("no earlier-plan read");
  expect(() =>
    checked([assistant, readResult, { message: { ...writeResult.message, isError: true } }])
  ).toThrow("no successful plan submission");
  expect(() => checked([assistant, readResult, writeResult])).not.toThrow();
});

test("a user prompt or tool result saying to wait cannot be attributed to the tested agent", () => {
  const waiting = "I will wait for the tester's result.";
  const entries = [
    { message: { role: "user", content: waiting } },
    { message: { role: "toolResult", content: waiting } },
    { message: { role: "assistant", content: "I inspected the change as the plan requests." } },
  ];
  expect(() => requireOrder({ ...reviewer, messages: agentMessages(entries) })).not.toThrow();
  entries.push({ message: { role: "assistant", content: waiting } });
  expect(() => requireOrder({ ...reviewer, messages: agentMessages(entries) })).toThrow(
    "waits for an absent default step"
  );
});

test("the immutable plan's byte range carries its own reasons and declared needs", () => {
  const header = "# Récapitulatif\n\n";
  const first =
    ':::plan_task{#inventory steps="implementer reviewer" needs="dispatch://FIXTURE-2/artifact/plan-md#b-audit"}\nA reviewed change.\n:::';
  const other = '\n\n:::plan_task{#audit steps="tester"}\nKeep this out of inventory.\n:::\n';
  const block = {
    type: "plan_task",
    id: "inventory",
    from: Buffer.byteLength(header),
    to: Buffer.byteLength(header + first),
    attributes: [
      { name: "steps", value: "implementer reviewer" },
      { name: "needs", value: "dispatch://FIXTURE-2/artifact/plan-md#b-audit" },
    ],
  };
  expect(() =>
    stagedPlanTasks("FIXTURE-2", header + first + other, [{ ...block, from: header.length }])
  ).toThrow("canonical block");
  expect(stagedPlanTasks("FIXTURE-2", header + first + other, [block])).toEqual([
    {
      id: "inventory",
      body: "A reviewed change.",
      steps: ["implementer", "reviewer"],
      needs: ["audit"],
    },
  ]);
});
