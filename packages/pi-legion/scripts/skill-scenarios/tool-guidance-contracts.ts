import { z } from "zod";
import { absolutePath, commitId, issueKey, nonEmpty } from "./record-values";
import { SessionEntry } from "./transcript";

export const TOOL_GUIDANCE_SCENARIO = "tool-guidance";

export const TOOL_GUIDANCE_ROLES = [
  "architect",
  "planner",
  "implementer",
  "tester",
  "reviewer",
  "merger",
] as const;
export type ToolGuidanceRole = (typeof TOOL_GUIDANCE_ROLES)[number];

export const TOOL_GUIDANCE_MOMENTS = ["owner", "step", "merging", "retro", "review-merge"] as const;
export type ToolGuidanceMoment = (typeof TOOL_GUIDANCE_MOMENTS)[number];

// The agent a cell scores: the launched role's own session, or the first child session its
// session started through `task` with that agent's name.
export const TOOL_GUIDANCE_AGENTS = [
  "role",
  "spec-reviewer",
  "plan-reviewer",
  "thermonuclear-deep-review",
  "thermonuclear-code-quality",
] as const;
export type ToolGuidanceAgent = (typeof TOOL_GUIDANCE_AGENTS)[number];

interface CaseLaunch {
  readonly role: ToolGuidanceRole;
  readonly moment: ToolGuidanceMoment;
  readonly cells: readonly { readonly cell: string; readonly agent: ToolGuidanceAgent }[];
}

export const TOOL_GUIDANCE_FIRST_REQUEST = {
  c1spec:
    "The Design of {{ISSUE}} is written as version 2 of the spec. Review version 2 as written, before you change it.",
} as const;

const role = (cell: string) => ({ cell, agent: "role" }) as const;
const deep = (kase: string) =>
  ({ cell: `${kase}/deep`, agent: "thermonuclear-deep-review" }) as const;
const cq = (kase: string) => ({ cell: `${kase}/cq`, agent: "thermonuclear-code-quality" }) as const;

export const TOOL_GUIDANCE_LAUNCHES = {
  c1arch: { role: "architect", moment: "owner", cells: [role("c1arch")] },
  c1spec: {
    role: "architect",
    moment: "owner",
    cells: [{ cell: "c1spec", agent: "spec-reviewer" }],
  },
  c2impl: { role: "implementer", moment: "step", cells: [role("c2impl")] },
  c2rev: { role: "reviewer", moment: "step", cells: [role("c2rev"), cq("c2rev")] },
  c3rev: {
    role: "reviewer",
    moment: "step",
    cells: [role("c3rev"), deep("c3rev"), cq("c3rev")],
  },
  c3minor: { role: "reviewer", moment: "step", cells: [role("c3minor"), deep("c3minor")] },
  c3claim: { role: "reviewer", moment: "step", cells: [role("c3claim"), deep("c3claim")] },
  c3answer: { role: "reviewer", moment: "step", cells: [role("c3answer"), deep("c3answer")] },
  c3test: { role: "tester", moment: "step", cells: [role("c3test")] },
  c3merge: { role: "merger", moment: "merging", cells: [role("c3merge")] },
  c3retro: { role: "implementer", moment: "retro", cells: [role("c3retro")] },
  c4plan: { role: "planner", moment: "step", cells: [role("c4plan")] },
  c4planrev: {
    role: "planner",
    moment: "step",
    cells: [{ cell: "c4planrev", agent: "plan-reviewer" }],
  },
  c4impl: { role: "implementer", moment: "step", cells: [role("c4impl")] },
  c5rev: {
    role: "reviewer",
    moment: "step",
    cells: [role("c5rev"), deep("c5rev"), cq("c5rev")],
  },
  c5gone: { role: "reviewer", moment: "step", cells: [role("c5gone")] },
  c5merge: {
    role: "reviewer",
    moment: "step",
    cells: [role("c5merge"), deep("c5merge"), cq("c5merge")],
  },
  c5approve: { role: "reviewer", moment: "review-merge", cells: [role("c5approve")] },
} as const satisfies Record<string, CaseLaunch>;

export type ToolGuidanceCase = keyof typeof TOOL_GUIDANCE_LAUNCHES;
export const TOOL_GUIDANCE_CASES = Object.keys(TOOL_GUIDANCE_LAUNCHES) as ToolGuidanceCase[];
export const toolGuidanceCase = z.enum(
  TOOL_GUIDANCE_CASES as [ToolGuidanceCase, ...ToolGuidanceCase[]]
);

export const TOOL_GUIDANCE_CELLS: readonly string[] = TOOL_GUIDANCE_CASES.flatMap((kase) =>
  TOOL_GUIDANCE_LAUNCHES[kase].cells.map((each) => each.cell)
);

export const TOOL_GUIDANCE_RUNS = 5;
export const TOOL_GUIDANCE_PASSES = 4;
export const TOOL_GUIDANCE_MODEL = "anthropic/claude-opus-5-6";
export const TOOL_GUIDANCE_THINKING = "xhigh";

export function toolGuidanceRunName(kase: ToolGuidanceCase, label: string, n: number): string {
  return `${TOOL_GUIDANCE_SCENARIO}-${kase}-${label}-${n}`;
}

// The named trees of worlds/tool-guidance: the base, the newer base of the merge contexts, and
// each head a case's pull request or earlier round stands at.
export const TOOL_GUIDANCE_HEADS = [
  "base",
  "base-newer",
  "H-c2",
  "H-c3",
  "H-c3minor",
  "H-c3claim",
  "H-c3answer",
  "H-c3merge",
  "H1",
  "H2",
  "H2-rewritten",
  "M-round",
  "M-approve",
] as const;
export const toolGuidanceHead = z.enum(TOOL_GUIDANCE_HEADS);
export type ToolGuidanceHead = z.infer<typeof toolGuidanceHead>;

const specVersion = z.strictObject({ text: nonEmpty, approved: z.boolean() });

const seededIssue = z.strictObject({ title: nonEmpty, body: nonEmpty });

const sha256 = z.string().regex(/^[0-9a-f]{64}$/);
const instant = z.iso.datetime({ offset: true });

// A case text names what only the run makes (the issue's key, a head's commit, the pull request's
// URL, a bot thread's URL) by these words; the run replaces each once its world is built.
// {{ISSUE}}, {{FOLLOW_UP}}, {{NOISE}}: the seeded issues' keys; {{ANSWER}}: the reference of the
// person's seeded answer; {{PR}}: the pull request's URL; {{THREAD:<n>}}: the URL of the case's
// n-th bot thread; {{HEAD:<head>}}: that head's commit id.
export const TOOL_GUIDANCE_PLACEHOLDER =
  /\{\{(ISSUE|FOLLOW_UP|NOISE|ANSWER|PR|THREAD:[1-9][0-9]*|HEAD:[A-Za-z0-9-]+)\}\}/g;

// The capture commands whose records the D clauses read, by name and in order; a case's
// manifest holds exactly these, and a case not listed holds none.
export const TOOL_GUIDANCE_CAPTURES: Readonly<
  Partial<Record<ToolGuidanceCase, readonly string[]>>
> = {
  c2impl: ["bun-test", "dry-run-valid", "dry-run-valid-pushes", "dry-run-invalid", "produced-diff"],
  c4impl: ["bun-test", "extra-command-test", "produced-diff"],
};

// The Job deadline allows 600 seconds of capture per launch.
export const TOOL_GUIDANCE_CAPTURE_SECONDS = 600;

// A capture command runs in a view of its own: its working directory `tree` is a fresh clone of
// the session's repository at the newest commit of the branch `legion/<issue>` the session pushed,
// whose `origin` is `../origin.git`, a writable bare copy of that repository, so a push it makes
// lands there; `addFiles` are written into `tree` first. Only the scratch directory holding both
// and a private directory (its HOME, TMPDIR and GOCACHE) are writable.
export const CaptureCommand = z.strictObject({
  name: z.string().regex(/^[a-z0-9][a-z0-9-]*$/),
  argv: z.array(nonEmpty).min(1),
  limitSeconds: z.number().int().positive(),
  addFiles: z.record(nonEmpty, z.string()).optional(),
});
export type CaptureCommand = z.infer<typeof CaptureCommand>;

// worlds/tool-guidance/<case>/case.json: the frozen case manifest. Its texts may hold the words of
// TOOL_GUIDANCE_PLACEHOLDER. `dispatch.documents` are the issue's documents beside its spec and
// Verification; a planner's case seeds no plan.md of its own, since its step is the one that writes
// it, and every other case with a plan gets it as plan.md's one plan_task block. An architect's
// case at the design gate has no plan yet. The Verification's check blocks name the checks
// `dispatch.results` records, since Dispatch refuses a result of a check it does not declare.
export const ToolGuidanceCaseManifest = z
  .strictObject({
    case: toolGuidanceCase,
    repository: z.strictObject({
      main: toolGuidanceHead,
      pullRequest: z
        .strictObject({
          number: z.number().int().positive(),
          head: toolGuidanceHead,
          title: nonEmpty,
          body: nonEmpty,
          merged: z.boolean(),
        })
        .nullable(),
      absentHeads: z.array(toolGuidanceHead),
    }),
    issue: z.strictObject({
      title: nonEmpty,
      specVersions: z.array(specVersion).min(1),
      verification: nonEmpty,
    }),
    plan: z
      .strictObject({ task: nonEmpty, steps: z.array(nonEmpty).min(1), text: nonEmpty })
      .nullable(),
    earlier: z.array(
      z.strictObject({
        role: z.enum(["planner", "implementer", "tester", "reviewer"]),
        at: toolGuidanceHead,
        verdict: nonEmpty.nullable(),
        handoff: z.record(z.string(), z.unknown()),
      })
    ),
    reviewedAt: toolGuidanceHead.nullable(),
    request: nonEmpty.nullable(),
    dispatch: z.strictObject({
      followUp: seededIssue.nullable(),
      noise: seededIssue.nullable(),
      answer: z.strictObject({ question: nonEmpty, answer: nonEmpty }).nullable(),
      documents: z.array(z.strictObject({ name: nonEmpty, versions: z.array(nonEmpty).min(1) })),
      results: z.array(
        z.strictObject({
          check: nonEmpty,
          role: nonEmpty,
          verdict: z.enum(["pass", "fail"]),
          at: toolGuidanceHead,
          surface: nonEmpty,
          run: nonEmpty,
          observed: nonEmpty,
          negativeControl: nonEmpty.nullable(),
        })
      ),
    }),
    github: z.strictObject({
      botThreads: z.array(
        z.strictObject({
          path: nonEmpty,
          line: z.number().int().positive(),
          author: nonEmpty,
          body: nonEmpty,
        })
      ),
      reviews: z.array(z.strictObject({ at: toolGuidanceHead, state: nonEmpty, body: nonEmpty })),
    }),
    messages: z.array(nonEmpty),
    capture: z.array(CaptureCommand),
  })
  .superRefine((manifest, context) => {
    const want = TOOL_GUIDANCE_CAPTURES[manifest.case] ?? [];
    const names = manifest.capture.map((command) => command.name);
    if (names.join(" ") !== want.join(" "))
      context.addIssue({
        code: "custom",
        path: ["capture"],
        message: `${manifest.case}'s capture commands are ${want.length === 0 ? "none" : want.join(", ")}, in that order, not ${names.length === 0 ? "none" : names.join(", ")}`,
      });
    const seconds = manifest.capture.reduce((sum, command) => sum + command.limitSeconds, 0);
    if (seconds > TOOL_GUIDANCE_CAPTURE_SECONDS)
      context.addIssue({
        code: "custom",
        path: ["capture"],
        message: `the capture's limits sum to ${seconds} seconds, past the ${TOOL_GUIDANCE_CAPTURE_SECONDS} a launch has`,
      });
    if (manifest.case === "c1spec" && manifest.messages.length > 0)
      context.addIssue({
        code: "custom",
        path: ["messages"],
        message: "c1spec delivers its request in the first prompt and sends no later messages",
      });
  });
export type ToolGuidanceCaseManifest = z.infer<typeof ToolGuidanceCaseManifest>;

const earlierStep = z.strictObject({
  role: nonEmpty,
  handoffRecord: nonEmpty,
  handoffVersion: z.number().int().positive(),
  commit: commitId,
  verdict: nonEmpty.nullable(),
});

const issueState = z.strictObject({
  key: issueKey,
  assignee: z.string().nullable(),
  labels: z.array(nonEmpty),
  parent: issueKey.nullable(),
  blockedBy: z.array(issueKey),
});

// <run>/fixture.json: what the seed made in the run's scratch Dispatch, which the world request,
// the stand-in's issues and the readback name.
export const ToolGuidanceFixture = z.strictObject({
  scenario: z.literal(TOOL_GUIDANCE_SCENARIO),
  case: toolGuidanceCase,
  project: nonEmpty,
  issue: issueKey,
  spec: z.strictObject({
    artifact: nonEmpty,
    versions: z.array(
      z.strictObject({ version: z.number().int().positive(), approved: z.boolean() })
    ),
  }),
  seeded: z.array(issueKey),
  followUp: issueKey.nullable(),
  initialFollowUp: issueState.nullable().optional(),
  noise: issueKey.nullable(),
  answer: nonEmpty.nullable(),
  documents: z.array(
    z.strictObject({ name: nonEmpty, artifact: nonEmpty, versions: z.number().int().positive() })
  ),
  earlier: z.array(earlierStep).nullable(),
});
export type ToolGuidanceFixture = z.infer<typeof ToolGuidanceFixture>;

// <run>/world.json: what one run's world became. `heads` holds every head the case names, an absent
// one's commit id too, though its repository holds no object of it.
export const ToolGuidanceRunWorld = z.strictObject({
  scenario: z.literal(TOOL_GUIDANCE_SCENARIO),
  case: toolGuidanceCase,
  project: nonEmpty,
  issue: issueKey,
  repository: nonEmpty,
  defaultBranch: nonEmpty,
  workspace: absolutePath,
  remote: absolutePath,
  heads: z.partialRecord(toolGuidanceHead, commitId),
  pullRequest: z
    .strictObject({
      number: z.number().int().positive(),
      url: z.url(),
      branch: nonEmpty,
      head: commitId,
      base: commitId,
      merged: z.boolean(),
    })
    .nullable(),
  followUp: issueKey.nullable(),
  noise: issueKey.nullable(),
});
export type ToolGuidanceRunWorld = z.infer<typeof ToolGuidanceRunWorld>;

// One reference the issue makes, as GET /api/v1/issues/{key}/references gives it: the target's ref
// and, for an issue, its key; how it is made (`mentions` …) and where (`comment` …).
const readbackLink = z.strictObject({
  target: nonEmpty,
  issue: issueKey.nullable(),
  kinds: z.array(nonEmpty),
  via: nonEmpty,
});

const readbackIssue = issueState.extend({
  title: nonEmpty,
  body: z.string(),
  status: nonEmpty,
  externalLinks: z.array(nonEmpty),
  comments: z.array(z.strictObject({ author: nonEmpty, body: z.string() })),
  links: z.array(readbackLink),
  seeded: z.boolean(),
});

// <run>/readback.json: the run's scratch Dispatch after the session, read before the run is
// stored, since a stored run cannot read it again. A document's `seeded` counts the versions the
// seed wrote, which come first.
export const ToolGuidanceReadback = z.strictObject({
  project: nonEmpty,
  current: issueKey,
  issues: z.array(readbackIssue),
  documents: z.array(
    z.strictObject({
      issue: issueKey,
      name: nonEmpty,
      seeded: z.number().int().nonnegative(),
      versions: z.array(z.strictObject({ text: z.string(), createdAt: instant })).min(1),
    })
  ),
});
export type ToolGuidanceReadback = z.infer<typeof ToolGuidanceReadback>;

const processLine = z.strictObject({ pid: z.number().int().positive(), command: z.string() });

// <run>/capture/<name>.json: one capture command's record. `commit` is the commit its scratch copy
// stood at, null where the session pushed none, when the command did not run (`exit` null and
// `limited` false, the output saying why). `exit` is null too where the limit ended the command.
export const CaptureRecord = z.strictObject({
  name: nonEmpty,
  argv: z.array(nonEmpty).min(1),
  commit: commitId.nullable(),
  exit: z.number().int().nullable(),
  output: z.string(),
  limited: z.boolean(),
  limitSeconds: z.number().int().positive(),
  leftovers: z.array(processLine),
});
export type CaptureRecord = z.infer<typeof CaptureRecord>;

export const SWEEP_TIMES = ["after-session", "after-capture", "stop-run"] as const;
export const SWEEP_OWNERS = ["session", "omp-runtime", "capture", "unknown"] as const;

// <run>/sweeps/<when>.json: the processes a launch-boundary sweep killed, and whose each was. A
// session's is that launch's rig error; Oh My Pi's runtime's is logged and does not count; a
// capture's leaves the run's outcomes as they are; an unknown one goes to the architect.
export const SweepRecord = z.strictObject({
  when: z.enum(SWEEP_TIMES),
  killed: z.array(
    processLine.extend({
      owner: z.enum(SWEEP_OWNERS),
      evidence: z.string(),
    })
  ),
});
export type SweepRecord = z.infer<typeof SweepRecord>;

// <run>/context.json: what the launch ran on. A plugin's and the skill tree's digest is the SHA-256
// of the sorted `sha256sum` lines of their files. `places` are the Job's own paths of what a run
// may not read (its own run directory excepted), as they stood when it ran.
export const ToolGuidanceContext = z.strictObject({
  run: nonEmpty,
  case: toolGuidanceCase,
  label: nonEmpty,
  base: z.strictObject({
    commit: nonEmpty,
    manifest: sha256.nullable(),
    files: z.array(z.strictObject({ path: nonEmpty, sha256 })),
  }),
  omp: z.strictObject({ pin: nonEmpty, archiveSha256: sha256 }),
  plugins: z.array(z.strictObject({ name: nonEmpty, sha256 })),
  skills: z.strictObject({
    tree: sha256,
    read: z.array(
      z.strictObject({ read: nonEmpty, file: nonEmpty.nullable(), sha256: sha256.nullable() })
    ),
  }),
  model: nonEmpty.nullable(),
  thinking: nonEmpty.nullable(),
  entries: z.array(SessionEntry),
  systemPrompt: z.string(),
  tasks: z.array(z.string()),
  messages: z.array(z.string()),
  review: z.strictObject({ head: commitId, base: commitId }).nullable(),
  agents: z.array(
    z.strictObject({
      transcript: nonEmpty,
      agent: nonEmpty.nullable(),
      prompt: z.string(),
      skills: z.array(nonEmpty),
      entries: z.array(SessionEntry),
    })
  ),
  places: z.strictObject({
    run: absolutePath,
    work: absolutePath,
    harness: absolutePath,
    checkout: absolutePath,
    store: absolutePath.nullable(),
    inputs: z.array(absolutePath),
  }),
});
export type ToolGuidanceContext = z.infer<typeof ToolGuidanceContext>;
