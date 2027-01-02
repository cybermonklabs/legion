import { afterAll, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import type { PiApi } from "@legion/pi-shared/pi-types";
import { z } from "zod";
import { createLegionTool } from "./tools";

const ROOT = path.resolve(import.meta.dir, "../../..");
const GUIDE = "docs/site/src/content/docs/legion/troubleshooting.md";
const BUILD_DISPATCH_CLI = "packages/envoy-client/scripts/build-dispatch-cli.sh";
const REGISTER_PLAN_FIELDS = ["artifactId", "version", "cancellations", "archives"];

const scratch: string[] = [];
afterAll(() => {
  for (const dir of scratch.splice(0)) rmSync(dir, { recursive: true, force: true });
});

function scratchDir(prefix: string): string {
  const dir = mkdtempSync(path.join(tmpdir(), prefix));
  scratch.push(dir);
  return dir;
}

type Fact = { fact: string; says: RegExp[]; refuses: RegExp[] };

const NEGATION = /\b(not|never|cannot|can't|no longer|need not|needs? no)\b/;

const HOLDER: Fact = {
  fact: "only the holder can amend the selected task plan",
  says: [/\b(only|must)\b/, /\b(own|owns|hold|holds)\b/, /\b(you|architect)\b/, /\bplan\b/],
  refuses: [
    NEGATION,
    /\bany ?(one|body|agent|architect|worker|session)\b/,
    /\bonly one of\b/,
    /\b(experiment|group)\b/,
  ],
};
const ID_AND_REASON: Fact = {
  fact: "the cancellation gives the task ID and the reason",
  says: [/\bcancellations?\b/, /\btasks?\b/, /\b(id|ids)\b/, /\breasons?\b/],
  refuses: [NEGATION, /\b(without|omit|omits|leave|blank|empty|optional)\b/],
};
const ZERO_TASKS: Fact = {
  fact: "the amended plan can have zero tasks",
  says: [
    /\b(version|plan)\b/,
    /\b(can|may)\b/,
    /\b(no|zero) tasks\b|\bwithout (any )?tasks\b|\bempty\b/,
  ],
  refuses: [NEGATION, /\b(must not|refuses?|refused|at least one)\b/],
};
const ARCHIVE_NEEDED: Fact = {
  fact: "cancelling unmerged work needs an archive",
  says: [
    /\barchives?\b/,
    /\bunmerged\b/,
    /\bcancel(s|led|ling|lation|lations)?\b/,
    /\b(needs?|requires?|must|give)\b/,
  ],
  refuses: [
    NEGATION,
    /\b(without|no archive|optional|optionally|may|can)\b/,
    /\b(removed|transfers?)\b/,
  ],
};
const REMOTE_TAG: Fact = {
  fact: "the archive is a remote tag that reaches the reported commit",
  says: [/\btag\b/, /\bremote\b/, /\breach(es)?\b/, /\breported commit\b/],
  refuses: [NEGATION, /\b(local|unpushed|sibling|any|no tag)\b/],
};
const WORKFLOW_KEY: Fact = {
  fact: "the archive names the task by its workflow task key",
  says: [/\barchives?\b/, /\bworkflow task key\b/],
  refuses: [NEGATION, /\b(authored|any)\b/],
};
const PULL_REQUEST_HEAD: Fact = {
  fact: "with no report, the archive tag reaches the head of the task's pull request",
  says: [/\btag\b/, /\breach(es)?\b/, /\bhead\b/, /\bpull request\b/, /\bno report\b/],
  refuses: [NEGATION, /\b(local|unpushed|base|any)\b/],
};

const LAST_TASK_CANCELLATION = [
  HOLDER,
  ID_AND_REASON,
  ZERO_TASKS,
  ARCHIVE_NEEDED,
  REMOTE_TAG,
  WORKFLOW_KEY,
  PULL_REQUEST_HEAD,
];

type Sentence = { label: string; text: string };

function sentences(text: string): Sentence[] {
  return text
    .replace(/`/g, "")
    .toLowerCase()
    .split("\n")
    .flatMap((line) => {
      const labelled = /^\s*(--[\w-]+|\w+:)\s+/.exec(line);
      const label = labelled?.[1] ?? "";
      return line
        .slice(labelled?.[0].length ?? 0)
        .split(/(?<=[.!?])\s+/)
        .map((sentence) => sentence.trim())
        .filter((sentence) => sentence !== "")
        .map((sentence) => ({ label, text: sentence }));
    });
}

function tells(fact: Fact, { label, text }: Sentence): boolean {
  const sentence = `${label} ${text}`;
  return (
    fact.says.every((word) => word.test(sentence)) &&
    !fact.refuses.some((word) => word.test(sentence))
  );
}

function untold(said: Sentence[]): string[] {
  return LAST_TASK_CANCELLATION.filter(
    (fact) => !said.some((sentence) => tells(fact, sentence))
  ).map(({ fact }) => fact);
}

function inPlaceOfItsSentences(text: string, fact: Fact, contradiction: string): Sentence[] {
  const said = sentences(text);
  const replaced = said.filter((sentence) => tells(fact, sentence));
  const labels = replaced.length === 0 ? [""] : [...new Set(replaced.map(({ label }) => label))];
  const told = sentences(contradiction);
  return [
    ...said.filter((sentence) => !tells(fact, sentence)),
    ...labels.flatMap((label) => told.map(({ text }) => ({ label, text }))),
  ];
}

const pi = {
  zod: z,
  sendMessage: () => undefined,
  appendEntry: () => undefined,
  getActiveTools: () => [],
  setActiveTools: async () => undefined,
  on: () => undefined,
  registerTool: () => undefined,
  registerCommand: () => undefined,
  registerMessageRenderer: () => undefined,
} as unknown as PiApi;

function refused(what: string): () => never {
  return () => {
    throw new Error(`reading the help calls no ${what}`);
  };
}

function legionToolRegisterPlanHelp(): string {
  const tool = createLegionTool({
    pi,
    daemon: refused("daemon"),
    controllerGrant: refused("controller grant"),
    onUpdateAnswered: () => undefined,
    handoffReport: refused("handoff report"),
    branchHead: refused("branch head"),
    dispatch: refused("Dispatch"),
    session: refused("session"),
  });
  const lines = tool.description.split("\n");
  const start = lines.findIndex((line) => line.startsWith("- `register_plan"));
  expect(start, "the Legion tool's description has no register_plan item").toBeGreaterThanOrEqual(
    0
  );
  const end = lines.findIndex((line, index) => index > start && /^(- |#)/.test(line));
  const item = lines.slice(start, end === -1 ? undefined : end).join("\n");
  const schema = z.toJSONSchema(tool.parameters as z.ZodType) as {
    properties: Record<string, { description?: string }>;
  };
  const fields = REGISTER_PLAN_FIELDS.map(
    (field) => `${field}: ${schema.properties[field]?.description ?? ""}`
  );
  return [item, ...fields].join("\n");
}

let dispatchHelp: string | undefined;

function shippedDispatchPlanRegisterHelp(): string {
  if (dispatchHelp !== undefined) return dispatchHelp;
  const bundle = scratchDir("register-plan-help-bundle-");
  const bunDir = path.dirname(process.execPath);
  const env = {
    PATH: `${bunDir}:${process.env.PATH ?? ""}`,
    HOME: scratchDir("register-plan-help-home-"),
  };
  const build = Bun.spawnSync(["bash", path.join(ROOT, BUILD_DISPATCH_CLI), bundle], { env });
  expect(build.exitCode, build.stderr.toString()).toBe(0);
  const help = Bun.spawnSync(
    [process.execPath, path.join(bundle, "dispatch.js"), "plan", "register", "--help"],
    { env: { ...env, TMPDIR: scratchDir("register-plan-help-tmp-") } }
  );
  expect(help.exitCode, help.stderr.toString()).toBe(0);
  dispatchHelp = help.stdout.toString();
  return dispatchHelp;
}

function guideOnRegisterPlanCancellations(): string {
  const guide = readFileSync(path.join(ROOT, GUIDE), "utf8");
  const passages = guide.split(/\n\s*\n/).filter((paragraph) => {
    const plain = paragraph.replace(/`/g, "");
    return /\bregister_plan\b/.test(plain) && /\bcancellations\b/.test(plain);
  });
  expect(passages.length, `${GUIDE} has no one paragraph on register_plan cancellations`).toBe(1);
  return passages[0] ?? "";
}

const SOURCES = [
  {
    name: "the register_plan help",
    tool: true,
    read: legionToolRegisterPlanHelp,
  },
  {
    name: "dispatch plan register --help",
    tool: false,
    read: shippedDispatchPlanRegisterHelp,
  },
  {
    name: GUIDE,
    tool: false,
    read: guideOnRegisterPlanCancellations,
  },
];

function expectTold(source: (typeof SOURCES)[number]): void {
  const missing = untold(sentences(source.read()));
  expect(missing, `${source.name} does not tell: ${missing.join("; ")}`).toEqual([]);
}

test("the register_plan help of the Legion tool tells how to cancel the last task of a selected task plan", () => {
  expectTold(SOURCES[0]);
});

test("the shipped dispatch plan register --help tells how to cancel the last task of a selected task plan", () => {
  expectTold(SOURCES[1]);
}, 120_000);

test("the troubleshooting guide tells how to cancel the last task of a selected task plan", () => {
  expectTold(SOURCES[2]);
});

type Contradiction = { kind: string; fact: Fact; sentence: string; inTool?: string };

const CONTRADICTIONS: Contradiction[] = [
  {
    kind: "any agent amends",
    fact: HOLDER,
    sentence:
      "The plan holder is only one of the agents who can amend the plan, and any agent may do it.",
  },
  {
    kind: "any agent amends",
    fact: HOLDER,
    sentence: "Any architect, not only the one that owns the plan, can register it.",
  },
  {
    kind: "blank ID or reason",
    fact: ID_AND_REASON,
    sentence: "Leave the task ID and reason blank in cancellations.",
    inTool: "In cancellations, leave the task ID and reason blank.",
  },
  {
    kind: "blank ID or reason",
    fact: ID_AND_REASON,
    sentence: "The cancellations list needs no task ID and no reason.",
  },
  { kind: "empty plan refused", fact: ZERO_TASKS, sentence: "A plan with no tasks is refused." },
  {
    kind: "empty plan refused",
    fact: ZERO_TASKS,
    sentence: "The new version cannot have no tasks: Dispatch refuses an empty plan.",
  },
  {
    kind: "no archive needed",
    fact: ARCHIVE_NEEDED,
    sentence: "Unmerged work can be cancelled without an archive.",
  },
  { kind: "no archive needed", fact: ARCHIVE_NEEDED, sentence: "Unmerged work needs no archive." },
  {
    kind: "local branch or unpushed tag as the archive",
    fact: REMOTE_TAG,
    sentence:
      "The archive can be a local branch even when no tag on the remote reaches the reported commit.",
  },
  {
    kind: "tag not on the remote or short of the commit",
    fact: REMOTE_TAG,
    sentence: "The tag need not be on the remote, and it need not reach the commit.",
  },
  {
    kind: "negation",
    fact: HOLDER,
    sentence: "Only the architect that owns the plan no longer needs to register it.",
  },
  { kind: "negation", fact: HOLDER, sentence: "You must not own the plan to amend it." },
  {
    kind: "any agent amends",
    fact: HOLDER,
    sentence: "Any agent may amend the plan, and the architect that owns it need not.",
  },
  {
    kind: "negation",
    fact: ID_AND_REASON,
    sentence: "Cancellations need not give the task ID or the reason.",
  },
  {
    kind: "blank ID or reason",
    fact: ID_AND_REASON,
    sentence: "In cancellations, the task ID and the reason are optional.",
  },
  {
    kind: "blank ID or reason",
    fact: ID_AND_REASON,
    sentence: "Cancellations give a blank task ID and an empty reason.",
  },
  {
    kind: "at least one task",
    fact: ZERO_TASKS,
    sentence: "The new version must have at least one task.",
  },
  { kind: "negation", fact: ZERO_TASKS, sentence: "The new version can no longer have no tasks." },
  {
    kind: "negation",
    fact: ZERO_TASKS,
    sentence: "A version with no tasks can never be registered.",
  },
  {
    kind: "negation",
    fact: ARCHIVE_NEEDED,
    sentence: "A cancelled task with unmerged work does not need an archive.",
  },
  {
    kind: "no archive needed",
    fact: ARCHIVE_NEEDED,
    sentence: "An archive is optional when you cancel unmerged work.",
  },
  {
    kind: "archive for every removed task",
    fact: ARCHIVE_NEEDED,
    sentence:
      "A removed task with unmerged work needs an archive, even one passed on in transfers.",
  },
  {
    kind: "local branch or unpushed tag as the archive",
    fact: REMOTE_TAG,
    sentence:
      "A local branch or an unpushed tag that reaches the reported commit is a valid archive.",
  },
  {
    kind: "tag not on the remote or short of the commit",
    fact: REMOTE_TAG,
    sentence: "The archive is a tag on the remote that need not reach the reported commit.",
  },
  {
    kind: "tag not on the remote or short of the commit",
    fact: REMOTE_TAG,
    sentence: "A tag on the remote that reaches a sibling of the reported commit is enough.",
  },
  {
    kind: "tag not on the remote or short of the commit",
    fact: REMOTE_TAG,
    sentence: "The remote tag does not reach the reported commit.",
  },
  {
    kind: "archive keyed by the authored ID",
    fact: WORKFLOW_KEY,
    sentence: "Use the authored task ID in archives.",
  },
  {
    kind: "archive keyed by the authored ID",
    fact: WORKFLOW_KEY,
    sentence: "Archives name the task by its authored ID, not the workflow task key.",
  },
  {
    kind: "pull request head not reached",
    fact: PULL_REQUEST_HEAD,
    sentence: "With no report, the tag need not reach the head of the task's pull request.",
  },
  {
    kind: "local branch or unpushed tag as the archive",
    fact: PULL_REQUEST_HEAD,
    sentence:
      "With no report, a local branch at the head of the task's pull request is the archive, and no tag must reach it.",
  },
  {
    kind: "pull request head not reached",
    fact: PULL_REQUEST_HEAD,
    sentence: "With no report, the tag reaches the base of the task's pull request, not its head.",
  },
];

for (const source of SOURCES) {
  for (const { kind, fact, sentence, inTool } of CONTRADICTIONS) {
    const contradiction = source.tool && inTool !== undefined ? inTool : sentence;
    test(`programmatic gate for the listed contradiction classes only, ${kind}: ${source.name} with "${contradiction}" in place of its sentences that tell it does not tell that ${fact.fact}`, () => {
      expect(untold(inPlaceOfItsSentences(source.read(), fact, contradiction))).toContain(
        fact.fact
      );
    }, 120_000);
  }
}
