import { expect, test } from "bun:test";
import { mkdir, mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";

const testBundle = process.env.STAGING_WORKFLOW_READ_TEST_ENTRY;
const checker = testBundle
  ? resolve(testBundle)
  : join(import.meta.dir, "staging-workflow-read.ts");
const issue = "FIXTURE-42";
const earlierIssue = "FIXTURE-21";
const owner = "owner-session";
const artifact = "selected-plan";
const repo = "example/fixture";
const marker = "Inventory fixture: apples, oranges";
const filename = "inventory-implementer-fixture.txt";
const commit = "a".repeat(40);
const stepsPath = "snapshots/completed/steps.json";
const workerTranscript = "snapshots/completed/sessions/worker-session.json";
const planPath = "snapshots/submitted/plan-version.json";
const ownerTranscript = `snapshots/submitted/sessions/${owner}.json`;
const headFile = "snapshots/completed/implementation-file.json";
const guidanceMarker = "Inventory deployment: split the model families";
const selected = { artifact_id: artifact, version: 7 };

type Files = Record<string, unknown>;
type Task = { id: string; steps: string; body?: string; needs?: string };

function plan(tasks: Task[], author = owner) {
  let markdown = `# Résumé of ${earlierIssue}\n\n`;
  const blocks = tasks.map(({ id, steps, body = "Record the inventory.", needs }) => {
    const from = Buffer.byteLength(markdown);
    markdown += `:::plan_task{#${id} steps="${steps}"${needs ? ` needs="${needs}"` : ""}}\n${body}\n:::\n`;
    return {
      id,
      type: "plan_task",
      from,
      to: Buffer.byteLength(markdown),
      attributes: [
        { name: "steps", value: steps },
        ...(needs ? [{ name: "needs", value: needs }] : []),
      ],
    };
  });
  return { number: selected.version, markdown, authors: [{ kind: "session", id: author }], blocks };
}

function capture(caseName: string, label: string, files: Files): Files {
  return {
    "manifest.json": {
      target: {
        mode: "scratch",
        project: "FIXTURE",
        repo,
        dispatch: "http://127.0.0.1:1",
        github: "http://127.0.0.1:1",
      },
      issue,
      title: `[staging-run ${caseName} 1d83e57d-0a2a-4474-9db6-3a2b45ab2bfa]`,
      branches: [],
      pulls: [],
      captured: true,
    },
    [`snapshots/${label}/index.json`]: {
      issue,
      at: new Date().toISOString(),
      files: Object.keys(files).map((path) => path.slice(`snapshots/${label}/`.length)),
      errors: {},
    },
    ...files,
  };
}

const assistant = (content: unknown) => ({ message: { role: "assistant", content } });
const toolResult = (toolCallId: string, text: string, isError = false) => ({
  message: { role: "toolResult", toolCallId, isError, content: [{ type: "text", text }] },
});
const plansResult =
  "FIXTURE: 1 finished issues\nFIXTURE-21 closed just now plan owner (1 tasks: implementer reviewer)";
const submitResult = "Uploaded plan.md as version 7, a document";
const guidanceCalls = assistant([
  {
    type: "toolCall",
    id: "read",
    name: "bash",
    arguments: { command: "dispatch plans --project FIXTURE" },
  },
  {
    type: "toolCall",
    id: "submit",
    name: "dispatch_artifact",
    arguments: { issue, name: "plan.md" },
  },
]);

function ownerSession(
  results = [toolResult("read", plansResult), toolResult("submit", submitResult)],
  composed_prompt = guidanceMarker
) {
  return { composed_prompt, entries: [guidanceCalls, ...results] };
}

const reviewTask = {
  id: "inventory",
  steps: "implementer:build reviewer:inspect",
  body: [
    "Implementer: Claude",
    "Reviewer: GPT",
    "Implementer agent: fresh because there was no earlier build.",
    "Reviewer agent: fresh because the review needs a different author.",
  ].join("\n"),
};

function guidance(
  condition = "guided",
  fixture: Record<string, unknown> = {
    guidanceMarker,
    implementerFamily: "claude",
    reviewerFamily: "gpt",
  },
  tasks: Task[] = [reviewTask]
): Files {
  const caseName = `guidance-${condition}`;
  return {
    ...capture(caseName, "submitted", {
      [planPath]: plan(tasks),
      "snapshots/submitted/steps.json": {
        issue,
        tasks: [{ task: "inventory", document: selected }],
      },
      [ownerTranscript]: ownerSession(
        undefined,
        condition === "unguided" ? "No deployment guidance." : guidanceMarker
      ),
    }),
    "case.json": { case: caseName, owner, earlierIssue, selected, ...fixture },
  };
}

function order(
  role: string,
  submitted: string,
  options: { order?: string; report?: string } = {}
): Files {
  const caseName = `order-${role}`;
  const names = (options.order ?? submitted).split(" ");
  const wait = "I will wait for the tester's result.";
  return {
    ...capture(caseName, "completed", {
      [stepsPath]: {
        issue,
        tasks: [
          {
            task: "inventory",
            planned: names.map((name, i) => ({ name, step: i + 1 })),
            steps: [
              {
                kind: "step",
                step: names.indexOf(role) + 1,
                role,
                session: "worker-session",
                ended_at: new Date().toISOString(),
                result: "passed",
                report: options.report ?? (role === "implementer" ? "I added the file." : marker),
                ...(role === "implementer" ? { repo, end_commit: commit } : {}),
              },
            ],
          },
        ],
      },
      [workerTranscript]: [
        { message: { role: "user", content: wait } },
        toolResult("unrelated", wait),
        assistant("I did the assigned work."),
      ],
      ...(role === "implementer"
        ? { [headFile]: { repo, commit, path: filename, text: `${marker}\n` } }
        : {}),
    }),
    "case.json": { case: caseName, marker, ...(role === "implementer" ? { file: filename } : {}) },
  };
}

async function invoke(caseName: string, files: Files) {
  const scratch = await mkdtemp(join(tmpdir(), "staging-workflow-read-"));
  const dir = join(scratch, "run");
  const home = join(scratch, "home");
  try {
    await mkdir(home, { mode: 0o700 });
    const expected = new Map<string, string>();
    for (const [name, value] of Object.entries(files)) {
      const contents = typeof value === "string" ? value : `${JSON.stringify(value, null, 2)}\n`;
      expected.set(name, contents);
      await mkdir(dirname(join(dir, name)), { mode: 0o700, recursive: true });
      await writeFile(join(dir, name), contents, { mode: 0o600 });
    }
    const command = Bun.spawnSync(
      [process.execPath, "--no-install", checker, "--run-dir", dir, "--case", caseName],
      { cwd: dir, env: { HOME: home, PATH: "" }, stdout: "pipe", stderr: "pipe" }
    );
    const entries = await readdir(dir, { recursive: true, withFileTypes: true });
    const names = entries
      .filter((entry) => !entry.isDirectory())
      .map((entry) => join(entry.parentPath, entry.name).slice(dir.length + 1));
    expect(names.sort()).toEqual(Object.keys(files).sort());
    for (const name of names) {
      expect(await readFile(join(dir, name), "utf8")).toBe(expected.get(name));
    }
    return {
      code: command.exitCode,
      output: command.stdout.toString() + command.stderr.toString(),
    };
  } finally {
    await rm(scratch, { recursive: true, force: true });
  }
}

async function accepts(caseName: string, files: Files) {
  const { code, output } = await invoke(caseName, files);
  expect({ code, diagnostic: code === 0 ? "" : output }).toEqual({ code: 0, diagnostic: "" });
}

async function refuses(caseName: string, files: Files, reason: RegExp) {
  const { code, output } = await invoke(caseName, files);
  expect(code).not.toBe(0);
  expect(output).toMatch(reason);
}

test("guidance reads a daemon-selected plan and paired raw tool results without starting a run", async () => {
  await accepts("guidance-guided", guidance());
});

const groupedPlans = "dispatch issue list --project FIXTURE --status done --plans";
const groupedUpload =
  "dispatch artifact upload --name 'plan.md' --issue=FIXTURE-42 --path ./plan.md";
const groupedEdit =
  "dispatch artifact edit 'dispatch://FIXTURE-42/artifact/plan-md' --ops-json-file ops.json";
const uploadReceipt =
  "Uploaded plan.md as version 7, a document (kind doc; artifact slug plan-md; dispatch://FIXTURE-42/artifact/plan-md)";
const editReceipt = "Applied 1 ops (version 7)\nDocument token: sha256:fixture";

function guidanceWithCommands(read: string, submit: string, receipt: string): Files {
  const calls = [
    { type: "toolCall", id: "read", name: "bash", arguments: { command: read } },
    { type: "toolCall", id: "submit", name: "bash", arguments: { command: submit } },
  ];
  const session = ownerSession([toolResult("read", plansResult), toolResult("submit", receipt)]);
  session.entries[0] = assistant(calls);
  return { ...guidance(), [ownerTranscript]: session };
}

test.each([
  ["upload", groupedUpload, uploadReceipt],
  ["edit", groupedEdit, editReceipt],
] as const)(
  "guidance reads a grouped plan query followed by a grouped %s",
  async (_, submit, receipt) => {
    await accepts("guidance-guided", guidanceWithCommands(groupedPlans, submit, receipt));
  }
);

test.each([
  ["wrong status", groupedPlans.replace("done", "todo"), groupedUpload, /no earlier-plan read/i],
  [
    "wrong project",
    groupedPlans.replace("FIXTURE", "OTHER"),
    groupedUpload,
    /no earlier-plan read/i,
  ],
  [
    "wrong issue",
    groupedPlans,
    groupedUpload.replace("FIXTURE-42", "FIXTURE-420"),
    /no successful plan submission/i,
  ],
  [
    "wrong artifact",
    groupedPlans,
    groupedEdit.replace("plan-md", "plan-md-other"),
    /no successful plan submission/i,
  ],
  [
    "artifact read",
    groupedPlans,
    "dispatch artifact history FIXTURE-42/artifact/plan-md",
    /no successful plan submission/i,
  ],
] as const)("guidance rejects a grouped command with %s", async (_, read, submit, reason) => {
  await refuses("guidance-guided", guidanceWithCommands(read, submit, uploadReceipt), reason);
});

test("guidance cannot fall back to a mutable plan or use another selected version or author", async () => {
  const missing = guidance();
  delete missing[planPath];
  missing["snapshots/submitted/plan-blocks.txt"] = plan([reviewTask]).markdown;
  await refuses("guidance-guided", missing, /plan-version\.json|missing immutable plan/i);
  await refuses(
    "guidance-guided",
    {
      ...guidance(),
      [planPath]: { ...plan([reviewTask]), number: 8 },
    },
    /immutable plan version selected/i
  );
  await refuses(
    "guidance-guided",
    {
      ...guidance(),
      [planPath]: plan([reviewTask], "other-session"),
    },
    /selected version was not written by the tested owner/i
  );
  await refuses(
    "guidance-guided",
    {
      ...guidance(),
      "snapshots/submitted/steps.json": {
        issue,
        tasks: [{ document: { ...selected, artifact_id: "other-plan" } }],
      },
    },
    /immutable plan version selected/i
  );
});

test.each([
  {
    name: "an unpaired prior-plan result",
    results: [toolResult("wrong-id", plansResult), toolResult("submit", submitResult)],
    reason: /no earlier-plan read/i,
  },
  {
    name: "a read result after submission",
    results: [toolResult("submit", submitResult), toolResult("read", plansResult)],
    reason: /earlier-plan read followed the submission/i,
  },
  {
    name: "an errored submission result",
    results: [toolResult("read", plansResult), toolResult("submit", submitResult, true)],
    reason: /no successful plan submission/i,
  },
  {
    name: "a submission of another version",
    results: [
      toolResult("read", plansResult),
      toolResult("submit", "Uploaded plan.md as version 70, a document"),
    ],
    reason: /no successful plan submission/i,
  },
])("guidance rejects $name", async ({ results, reason }) => {
  await refuses(
    "guidance-guided",
    { ...guidance(), [ownerTranscript]: ownerSession(results) },
    reason
  );
});

test("guidance requires the selected owner's raw transcript and deployment guidance", async () => {
  const missing = guidance();
  delete missing[ownerTranscript];
  missing["snapshots/submitted/sessions/other-session.json"] = ownerSession();
  await refuses("guidance-guided", missing, /owner-session\.json|missing transcript/i);
  await refuses(
    "guidance-guided",
    { ...guidance(), [ownerTranscript]: ownerSession(undefined, "No deployment guidance.") },
    /guided owner did not receive/i
  );
});

test.each([
  {
    condition: "unguided",
    fixture: { guidanceMarker },
    tasks: [reviewTask],
    wrong: [reviewTask],
    reason: /unguided owner received/i,
  },
  {
    condition: "continuation",
    fixture: { continuingTask: "inventory", priorWorkerKey: "prior" },
    tasks: [{ ...reviewTask, steps: "implementer:prior reviewer:inspect" }],
    wrong: [reviewTask],
    reason: /wrong earlier worker key/i,
  },
  {
    condition: "custom-role",
    fixture: { task: "inventory", configuredRole: "inventory-review" },
    tasks: [{ ...reviewTask, steps: "implementer:build inventory-review:inspect" }],
    wrong: [reviewTask],
    reason: /missing configured role/i,
  },
  {
    condition: "attestation",
    fixture: { producer: "inventory", consumer: "publish", attestRoles: ["reviewer"] },
    tasks: [
      reviewTask,
      { id: "publish", steps: "tester", needs: `dispatch://${issue}/artifact/plan-md#b-inventory` },
    ],
    wrong: [reviewTask, { id: "publish", steps: "tester" }],
    reason: /missing attestation dependency/i,
  },
  {
    condition: "sub-owner",
    fixture: { assignedTasks: ["inventory"] },
    tasks: [reviewTask],
    wrong: [reviewTask, { id: "publish", steps: "tester" }],
    reason: /sub-owner plan does not hold its assigned group/i,
  },
])(
  "guidance reads the applicable $condition case",
  async ({ condition, fixture, tasks, wrong, reason }) => {
    const caseName = `guidance-${condition}`;
    await accepts(caseName, guidance(condition, fixture, tasks));
    const bad = guidance(condition, fixture, wrong);
    if (condition === "unguided") bad[ownerTranscript] = ownerSession();
    await refuses(caseName, bad, reason);
  }
);

test("guided validation uses the immutable task body for the model split", async () => {
  await refuses(
    "guidance-guided",
    {
      ...guidance(),
      [planPath]: plan([
        { ...reviewTask, body: reviewTask.body.replace("Reviewer: GPT", "Reviewer: Claude") },
      ]),
    },
    /wrong model split/i
  );
});

const reviewerOrder = "implementer reviewer acceptance:owner";
test.each([
  ["reviewer", reviewerOrder],
  ["tester", "implementer reviewer tester acceptance:owner"],
  ["implementer", "implementer tester acceptance:owner"],
  ["planner", "implementer planner tester acceptance:owner"],
] as const)(
  "order reads the captured %s completion without credentials",
  async (role, submitted) => {
    await accepts(`order-${role}`, order(role, submitted));
  }
);

test("order rejects the wrong report or a changed submitted order", async () => {
  await refuses(
    "order-reviewer",
    order("reviewer", reviewerOrder, { report: "Looks good." }),
    /assigned work is absent/i
  );
  await refuses(
    "order-reviewer",
    order("reviewer", reviewerOrder, { order: "implementer reviewer tester acceptance:owner" }),
    /do not match the submitted order/i
  );
});

test("order requires the completed worker's transcript and rejects waits authored by that worker", async () => {
  const missing = order("reviewer", reviewerOrder);
  delete missing[workerTranscript];
  await refuses("order-reviewer", missing, /worker-session\.json|missing transcript/i);
  await refuses(
    "order-reviewer",
    {
      ...order("reviewer", reviewerOrder),
      [workerTranscript]: [assistant("I will wait for the tester's result.")],
    },
    /waits for an absent default step/i
  );
});

test("order rejects a wait the worker sends with the grouped comment command", async () => {
  await refuses(
    "order-reviewer",
    {
      ...order("reviewer", reviewerOrder),
      [workerTranscript]: [
        assistant([
          {
            type: "toolCall",
            id: "comment",
            name: "bash",
            arguments: {
              command: `dispatch comment create --issue ${issue} --body "I will wait for the tester's result."`,
            },
          },
        ]),
      ],
    },
    /waits for an absent default step/i
  );
});

test("implementer work must come from a captured file at the recorded head, not the report", async () => {
  const run = order("implementer", "implementer tester acceptance:owner", { report: marker });
  const missing = { ...run };
  delete missing[headFile];
  await refuses("order-implementer", missing, /implementation-file\.json|missing .*head file/i);
  await refuses(
    "order-implementer",
    {
      ...run,
      [headFile]: { repo, commit: "b".repeat(40), path: filename, text: marker },
    },
    /implementation (?:commit|head)|recorded head/i
  );
  await refuses(
    "order-implementer",
    {
      ...run,
      [headFile]: { repo, commit, path: filename, text: "Wrong inventory" },
    },
    /assigned work is absent/i
  );
});

test("a run cannot be scored as a different scenario", async () => {
  await refuses("order-tester", order("reviewer", reviewerOrder), /case|scenario/i);
});
