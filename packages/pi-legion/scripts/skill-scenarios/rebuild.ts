#!/usr/bin/env bun
import { createHash, randomUUID } from "node:crypto";
import { constants } from "node:fs";
import {
  appendFile,
  mkdir,
  mkdtemp,
  open,
  readFile,
  rm,
  unlink,
  writeFile,
} from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { issueProject } from "@legion/contracts";
import {
  DEFAULT_ISSUE_READ_EVENTS,
  DISPATCH_AS_OF_TOKEN_NOT_SERVED,
  IDEMPOTENCY_KEY_HEADER,
} from "@legion/contracts/dispatch-api-constants";
import {
  DISPATCH_AS_OF_HEADER,
  DISPATCH_AS_OF_NOT_SERVED,
  DISPATCH_ASKS_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import { DISPATCH_PLANS_DEFAULT_COUNT } from "@legion/contracts/dispatch-tools";
import { goBlankPattern } from "@legion/contracts/go-blank";
import { outage } from "@legion/contracts/http-status";
import { bodyWasCut, carriedItem } from "@legion/envoy-client/delivery";
import { isCut } from "@legion/envoy-client/dispatch-config";
import type { Server } from "bun";
import { z } from "zod";
import { applyRebuildPatch, caseGit, gitEnvironment } from "./case-patch";
import {
  type DispatchCredentials,
  dispatchGet,
  outRefusal,
  parseInstant,
  resolveDispatch,
} from "./production-dispatch";
import {
  FENCE,
  parsedJson,
  ReplayWrites,
  recordedWriteRefusal,
  type ServedRead,
} from "./replay-writes";
import {
  commitId,
  type DispatchReadLine,
  DocumentText,
  GhRoute,
  issueKey,
  nonEmpty,
  type ROUND_TRIP_PATHS,
} from "./scored-runs-contracts";
import { SessionEntry } from "./transcript";

const REPOSITORY = "cybermonklabs/legion";
const DISPATCH_READ = /^\/api\/v1\/[!-~]+$/;
const ScratchName = z.string().regex(/^[A-Za-z0-9][A-Za-z0-9_-]*$/);
const ReadPath = z
  .string()
  .regex(DISPATCH_READ)
  .refine((value) => {
    const url = new URL(value, "http://localhost");
    return (
      `${url.pathname}${url.search}` === value && url.hash === "" && !url.searchParams.has("as_of")
    );
  });

function isJsonText(text: string): boolean {
  try {
    JSON.parse(text);
    return true;
  } catch {
    return false;
  }
}

/** Text that is one JSON value, as Dispatch's API answers. */
const JsonText = z.string().refine(isJsonText, { message: "must be JSON text" });

export const CASE_ROLES = ["implementer", "merger", "architect", "reviewer"] as const;
export const CASE_MOMENTS = [
  "retro",
  "merging",
  "notice",
  "accepting",
  "implementing",
  "reviewing",
  "retro-closed",
  "retro-merged",
  "child-status",
  "planning",
] as const;

const CaseWorldFields = z.strictObject({
  role: z.enum(CASE_ROLES),
  moment: z.enum(CASE_MOMENTS),
  phase: z.enum(["retro", "merging"]).optional(),
  steps: z.array(nonEmpty).nonempty(),
  // Required at every moment but planning (CaseWorld): an owner's turn before its first plan has
  // no pull request yet.
  pull: z
    .strictObject({
      number: z.number().int().positive(),
      base: nonEmpty,
      baseCommit: commitId,
      head: nonEmpty,
    })
    .optional(),
  anchors: z.array(nonEmpty).nonempty().optional(),
  /** `stored` hands the launcher the stored task text (`runStagedCase`); absent hands it none. */
  task: z.literal("stored").optional(),
  /** The one fact a rebuilt case changed, in one sentence: data for the judge's input. */
  fact: nonEmpty.optional(),
  /** The issue whose architect the owner is, where that is not `issue.key`. */
  owner: issueKey.optional(),
  /** The issues whose first plan the real turn wrote; `[issue.key]` when absent. */
  plans: z
    .array(issueKey)
    .nonempty()
    .refine((keys) => new Set(keys).size === keys.length, {
      message: "world.plans must name each issue once",
    })
    .optional(),
  /** `answered` has the Dispatch stand-in answer the agent's writes as Dispatch does, keep each in
   * the run's record and send none (replay-writes.ts); absent answers each 403. */
  writes: z.literal("answered").optional(),
  /** The keys the real turn's filings got, in order: the stand-in gives the n-th filing the n-th. */
  filed: z
    .array(issueKey)
    .refine((keys) => new Set(keys).size === keys.length, {
      message: "world.filed must name each key once",
    })
    .optional(),
  /** Keys no issue holds, which the stand-in gives each filing past `filed`. */
  spareKeys: z
    .array(issueKey)
    .nonempty()
    .refine((keys) => new Set(keys).size === keys.length, {
      message: "world.spareKeys must name each key once",
    })
    .optional(),
  /** `credentials` has the stage scan a planning case for credentials and private keys alone,
   * by gitleaks' default rules (`scanForCredentials`); absent runs the public leak check, as for
   * every other case. Every case is held to the rule bet-992 first (`bet992Refusal`). */
  scan: z.literal("credentials").optional(),
  github: z.array(GhRoute),
  dispatch: z
    .array(z.strictObject({ path: ReadPath, body: JsonText }))
    .refine((reads) => new Set(reads.map((read) => read.path)).size === reads.length, {
      message: "Dispatch override paths must be unique",
    })
    .optional(),
  input: z
    .discriminatedUnion("kind", [
      z.strictObject({ kind: z.literal("comment"), body: nonEmpty, issue: issueKey.optional() }),
      z.strictObject({ kind: z.literal("envoy"), message: nonEmpty }),
    ])
    .optional(),
  evidence: z
    .strictObject({
      failedCheck: nonEmpty.optional(),
      reviewThread: z
        .strictObject({
          id: nonEmpty,
          url: nonEmpty,
          comment: z.number().int().positive().optional(),
        })
        .optional(),
      laneOutput: nonEmpty.optional(),
      changedTextPath: nonEmpty.optional(),
      programNames: z
        .array(z.strictObject({ name: nonEmpty, definingPath: nonEmpty }))
        .nonempty()
        .optional(),
    })
    .optional(),
});
export const CaseWorld = CaseWorldFields.refine(
  ({ moment, phase }) => phase === undefined || moment === "notice",
  { path: ["phase"], message: "phase is only valid at the notice moment" }
).superRefine(({ moment, pull, anchors, filed, spareKeys, scan }, context) => {
  if (spareKeys?.some((key) => filed?.includes(key))) {
    context.addIssue({
      code: "custom",
      path: ["spareKeys"],
      message: "world.spareKeys must hold no key of world.filed",
    });
  }
  if (scan !== undefined && moment !== "planning") {
    context.addIssue({
      code: "custom",
      path: ["scan"],
      message: "world.scan is only valid at the planning moment",
    });
  }
  if (moment === "planning") return;
  if (pull === undefined) {
    context.addIssue({
      code: "custom",
      path: ["pull"],
      message: `world.pull is required at the ${moment} moment`,
    });
  }
  if (anchors === undefined) {
    context.addIssue({
      code: "custom",
      path: ["anchors"],
      message: `world.anchors is required at the ${moment} moment`,
    });
  }
});
export type CaseWorld = z.infer<typeof CaseWorld>;

export const RebuildCase = z
  .strictObject({
    id: ScratchName,
    issue: z.strictObject({
      key: issueKey,
      repository: z.string().regex(/^[\w.-]+\/[\w.-]+$/),
    }),
    commit: commitId,
    patch: nonEmpty.optional(),
    at: z.string().refine(isCut, "at must be a broker cut with at most six fractional digits"),
    session: z.strictObject({ path: z.string().min(1), entry: z.string().min(1) }),
    dispatchReads: z.array(ReadPath).default([]),
    world: CaseWorld,
  })
  .refine(({ issue, world }) => world.plans === undefined || world.plans.includes(issue.key), {
    path: ["world", "plans"],
    message: "world.plans must hold issue.key",
  })
  .refine(
    (input) => {
      const filed = filedPlans(input);
      return (
        !filed.has(input.issue.key) ||
        (input.world.owner !== undefined && !filed.has(input.world.owner))
      );
    },
    {
      path: ["world", "owner"],
      message:
        "world.owner must name an issue that stood at the case's time when issue.key is filed in the turn",
    }
  );
export type RebuildCase = z.infer<typeof RebuildCase>;

/** The issues of a case's `world.plans` that its turn filed (`world.filed`), when its writes are
 * answered: absent at the case's time, so the stage captures none of their reads and the run
 * serves them from the agent's own filings. */
function filedPlans({
  issue,
  world,
}: {
  readonly issue: { readonly key: string };
  readonly world: CaseWorld;
}): ReadonlySet<string> {
  if (world.writes !== "answered") return new Set();
  return new Set((world.plans ?? [issue.key]).filter((key) => world.filed?.includes(key)));
}

const ReadAnswer = {
  path: ReadPath,
  status: z.number().int().min(200).max(499),
  contentType: z.string(),
};
/** One answer as Dispatch sent it: its body as text when it is UTF-8, else its bytes in base64. */
const RecordedRead = z.union([
  z.strictObject({ ...ReadAnswer, body: z.string() }),
  z.strictObject({ ...ReadAnswer, bodyBase64: z.base64() }),
]);
type RecordedRead = z.infer<typeof RecordedRead>;

/** The Job's trusted step reads `task` to check the case's role and moment against its row;
 * `runStagedCase` hands it to the launcher only when `world.task` is `stored`. `withheld` names
 * each document read the stage held out of `dispatch` (`withheldRead`), which the replay answers
 * as uncaptured and logs as withheld. */
const StagedCase = z.strictObject({
  version: z.literal(1),
  id: ScratchName,
  issue: RebuildCase.shape.issue,
  commit: RebuildCase.shape.commit,
  patch: RebuildCase.shape.patch,
  at: RebuildCase.shape.at,
  task: z.string().min(1),
  dispatch: z.array(RecordedRead),
  withheld: z.array(ReadPath).default([]),
  world: CaseWorld,
});
type StagedCase = z.infer<typeof StagedCase>;

export type Environment = Readonly<Record<string, string | undefined>>;
/** Makes a detached checkout of commit in directory, with no remote. */
type Checkout = (commit: string, directory: string) => Promise<void>;
type ScanResult = "clean" | "refused";
/** The credentials form's answer (`scanForCredentials`): on a refusal, the ids of the gitleaks
 * rules that matched, and never the text they matched. */
type CredentialScan = { result: ScanResult; rules: readonly string[] };
type Staging = {
  put: (object: string, file: string) => Promise<void>;
  delete: (object: string) => Promise<void>;
};

/** The reads a capture goes on to make, from the answers it holds so far: every path wanted, read
 * or not. The capture reads each one it has not read and asks again, until nothing is new. */
type FollowReads = (answers: readonly RecordedRead[]) => readonly string[];

/** A read Dispatch serves no answer of at the case's time (`notServedAtTheCut`): its path as the
 * CLI sends it, and the code of Dispatch's refusal. */
type UncapturedRead = { path: string; code: string };

/** What a capture holds: each answer Dispatch gave at the case's time, and each read it served no
 * answer of then, both in the order read. */
type DispatchCapture = { answers: RecordedRead[]; uncaptured: UncapturedRead[] };

type RebuildDependencies = {
  fetchCommits: (commits: readonly string[], directory: string) => Promise<void>;
  dispatch: (
    env: Environment,
    paths: readonly string[],
    at: string,
    follow?: FollowReads
  ) => Promise<DispatchCapture>;
  transcript: (sessionPath: string) => Promise<string>;
  /** The public leak check, for a case without `world.scan` (`scanWithLeakGuard`). */
  scan: (file: string) => Promise<ScanResult>;
  /** The credentials form, for a case whose `world.scan` is `credentials` (`scanForCredentials`). */
  scanCredentials: (file: string) => Promise<CredentialScan>;
  staging: Staging;
  // Return only after all runs have ended, including on failure.
  runJobs: (object: string) => Promise<void>;
};

/** A row of the stage's record, `rebuild.jsonl`, beside the case's id. A read Dispatch serves no
 * answer of at the case's time is an `uncaptured` row, its reason the code of that refusal; a
 * document read the stage holds out of the bundle is a `withheld` row (`withheldRead`); a refusal
 * under the rule bet-992 names the read that refused it (`bet992Refusal`). */
type CaseEvent =
  | { event: "dispatch"; result: "refused" | "unavailable"; reason: string }
  | { event: "dispatch"; result: "uncaptured"; path: string; reason: string }
  | { event: "withheld"; path: string; reason: string }
  | { event: "patch"; result: "refused"; reason: string }
  | {
      event: "scan";
      result: ScanResult | "unavailable";
      rules?: readonly string[];
      path?: string;
    }
  | { event: "staging" | "staged" | "deleted"; object: string; sha256: string };

async function append(file: string, row: object): Promise<void> {
  await appendFile(file, `${JSON.stringify(row)}\n`, { mode: 0o600 });
}

function sha256(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

function checkRepository(repository: string): void {
  if (repository !== REPOSITORY) {
    throw new Error(`cannot rebuild repository ${repository}; only ${REPOSITORY} is supported`);
  }
}

const TextContent = z.union([
  z.string(),
  z.array(z.looseObject({ type: z.string(), text: z.string().optional() })),
]);
const SessionMessage = SessionEntry.shape.message.unwrap();
/** `SessionEntry` with `message.content` widened to also accept a bare string, which Oh My Pi
 * writes for user task messages while `transcript.ts`'s other readers expect content parts. */
const TranscriptEntry = SessionEntry.extend({
  message: SessionMessage.extend({
    content: TextContent.optional(),
  }).optional(),
});
const EntryPatches = z.object({
  patches: z.array(
    z.object({
      entryId: z.string(),
      entry: z.object({ content: TextContent.optional() }).optional(),
    })
  ),
});

function readTask(transcript: string, selected: string, cut: string): string {
  const cutInstant = parseInstant(cut);
  if (cutInstant === undefined) throw new Error("the case's time is not an RFC 3339 instant");
  let content: unknown;
  let found = false;
  let custom = false;
  for (const line of transcript.split("\n")) {
    if (!line.trim()) continue;
    const entry = TranscriptEntry.parse(JSON.parse(line));
    if (entry.timestamp === undefined) continue;
    const instant = parseInstant(entry.timestamp);
    if (instant === undefined) throw new Error("the session store has a non-RFC 3339 entry time");
    if (instant > cutInstant) continue;
    if (entry.id === selected) {
      if (found) throw new Error("the session store repeats the case's task entry");
      if (entry.type === "message" && entry.message?.role === "user")
        content = entry.message.content;
      else if (entry.type === "custom_message") {
        content = entry.content;
        custom = true;
      } else throw new Error("the named session entry is not a task message");
      found = true;
    } else if (custom && entry.type === "custom" && entry.customType === "entry_patch") {
      for (const patch of EntryPatches.parse(entry.data).patches) {
        if (patch.entryId === selected && patch.entry?.content !== undefined) {
          content = patch.entry.content;
        }
      }
    }
  }
  if (!found) throw new Error("the session store has no named task entry at the case's time");
  const parts = TextContent.parse(content);
  const task =
    typeof parts === "string"
      ? parts
      : parts
          .map((part) => {
            if (part.type !== "text" || part.text === undefined) {
              throw new Error("the named task entry contains non-text content");
            }
            return part.text;
          })
          .join("\n");
  if (!task.trim()) throw new Error("the named task entry has no text");
  return task;
}

const WHOAMI = "/api/v1/whoami";

/**
 * The answer `GET /api/v1/whoami` gives a read-only token cut at `at`, as the capture's own is,
 * with no identity in it, neither the rebuilding session's nor the agent's. A planning case's
 * bundle serves it. Each read command of the dispatch CLI reads whoami first and reads at the cut
 * it names (`readAtCut`, envoy-client's dispatch-commands/as-of.ts): it sends `as_of` with each
 * read of a route that holds history, which the replay stand-in takes for the captured read, and
 * it leaves out each part only a route with no history answers (the issue's references, the
 * reference graph, coverage, the agents' liveness), which no capture at a cut can read. No write
 * command reads whoami, so the agent's writes go out as before.
 */
function cutWhoami(at: string): RecordedRead {
  return {
    path: WHOAMI,
    status: 200,
    contentType: "application/json",
    body: JSON.stringify({
      kind: "agent",
      owner: null,
      service: null,
      session: null,
      project: null,
      scopes: ["read"],
      cut: at,
      sign_in_required: false,
    }),
  };
}

/** A read's path and query as the dispatch CLI builds them (`DispatchClient`'s `#url`,
 * envoy-client's dispatch-http.ts): each segment URI-encoded, then each query member in order,
 * as `URLSearchParams` writes it. */
function cliRoute(
  segments: readonly string[],
  query: Readonly<Record<string, string | number | boolean>> = {}
): string {
  const url = new URL(
    segments.map((segment) => encodeURIComponent(segment)).join("/"),
    "http://x/"
  );
  for (const [name, value] of Object.entries(query)) url.searchParams.set(name, String(value));
  return `${url.pathname}${url.search}`;
}

/** The members of a captured issue read that the fixed reads of a planning case follow. */
const FollowedIssue = z.looseObject({
  last_seq: z.number().int().nonnegative(),
  parent: z.string().min(1).nullish(),
  artifacts: z
    .array(
      z.looseObject({
        id: z.string().min(1),
        kind: z.string(),
        versions: z.array(z.looseObject({ number: z.number().int() })).nullish(),
      })
    )
    .nullish(),
});
type FollowedIssue = z.infer<typeof FollowedIssue>;

/** The events of a captured events page, as far as `eventTextsWhole` reads them. */
const EventsPage = z.array(
  z.looseObject({ type: z.string(), issue_key: z.string().nullish(), payload: z.unknown() })
);

/** The body of the issue read of `route`, or the refusal of a read that holds no issue at the
 * case's time. */
function issueBodyOf(route: string, read: RecordedRead | undefined): string {
  if (read === undefined) throw new DispatchRefusal(`Dispatch GET ${route} was not captured`);
  if (read.status !== 200)
    throw new DispatchRefusal(`Dispatch GET ${route} answered ${read.status}`);
  if (!("body" in read)) {
    throw new DispatchRefusal(`Dispatch GET ${route} answered with a non-UTF-8 body`);
  }
  return read.body;
}

/** The whole comment or message each event of a captured events page carries in part, read as
 * `eventTextsWhole` reads it (`wholeCarriedBody`, envoy-client's delivery.ts): a comment by its
 * id, an issue's message under its issue. A message of no issue is read through a session, which
 * no issue read names, so it is not read. */
function carriedBodyReads(read: RecordedRead | undefined): string[] {
  if (read === undefined || read.status !== 200 || !("body" in read)) return [];
  const events = EventsPage.safeParse(parsedJson(read.body));
  if (!events.success) return [];
  return events.data.flatMap((event) => {
    if (!bodyWasCut(event.payload)) return [];
    const item = carriedItem({ ...event, issue_key: event.issue_key ?? null });
    if (item === undefined) return [];
    if (item.resource === "comment") return [cliRoute(["api", "v1", "comments", item.id])];
    return item.issueKey === null
      ? []
      : [cliRoute(["api", "v1", "issues", item.issueKey, "messages", item.id])];
  });
}

/**
 * The fixed reads of a planning case (`FollowReads`): what every owner may read before its first
 * plan, at the case's cut, for each issue of `world.plans` and for `world.owner`, each path as the
 * dispatch CLI of this repository sends it, from the answers captured so far.
 *
 * - `dispatch read --issue <KEY>` at a cut (`readCommand`, envoy-client's dispatch-commands/read.ts):
 *   the issue, the page of its newest DEFAULT_ISSUE_READ_EVENTS events (`DispatchClient.read`), and
 *   the whole of each comment or message an event carries in part (`carriedBodyReads`);
 * - its comments, as `dispatch read --ref dispatch://<KEY>/comments` reads them (`getComments`);
 * - `dispatch doc-read --issue <KEY> --artifact <slug>` for each document the issue lists
 *   (`docReadCommand`, dispatch-commands/documents.ts): beside the issue and its comments, a
 *   document's text (`docRead`), or the latest version of a file or a picture (`readUploadedFile`);
 * - `dispatch plans --project <PROJECT>` (`plansCommand`), its project the issue key's;
 * - for an issue of `world.plans`, the documents list `dispatch artifact --issue <KEY>` reads
 *   before an upload (`artifactCommand`'s `listIssueArtifacts`);
 * - the issue read and the comments of each ancestor, up the `parent` chain to an issue with none.
 *
 * An issue of `world.plans` that the turn filed (`filedPlans`) stood at no time the cut reads, so
 * none of its reads is captured: the run serves them from the agent's own filing. An issue read of
 * the walk that holds no issue at the cut refuses the case, as the case's own issue read does.
 */
function planningReads(input: RebuildCase, answers: readonly RecordedRead[]): string[] {
  const byPath = new Map(answers.map((read) => [read.path, read]));
  const paths: string[] = [];
  // The issue as captured, or undefined while its read is not captured yet.
  const issueReads = (key: string): FollowedIssue | undefined => {
    const route = cliRoute(["api", "v1", "issues", key]);
    paths.push(route, cliRoute(["api", "v1", "issues", key, "comments"]));
    const read = byPath.get(route);
    if (read === undefined) return undefined;
    const issue = FollowedIssue.safeParse(parsedJson(issueBodyOf(route, read)));
    if (!issue.success) throw new DispatchRefusal(`Dispatch GET ${route} answered no issue`);
    const events = cliRoute(["api", "v1", "issues", key, "events"], {
      after: Math.max(0, issue.data.last_seq - DEFAULT_ISSUE_READ_EVENTS),
      limit: DEFAULT_ISSUE_READ_EVENTS,
    });
    paths.push(events, ...carriedBodyReads(byPath.get(events)));
    return issue.data;
  };
  const planned: readonly string[] = input.world.plans ?? [input.issue.key];
  const owner = input.world.owner === undefined ? [] : [input.world.owner];
  const filed = filedPlans(input);
  const walked = new Set<string>();
  for (const key of new Set([...planned, ...owner])) {
    const issue = filed.has(key) ? undefined : issueReads(key);
    if (planned.includes(key) && !filed.has(key)) {
      paths.push(cliRoute(["api", "v1", "issues", key, "artifacts"]));
    }
    const project = issueProject(key);
    if (project !== undefined) {
      paths.push(
        cliRoute(["api", "v1", "projects", project, "plans"], {
          planned_or_rated: true,
          limit: DISPATCH_PLANS_DEFAULT_COUNT,
        })
      );
    }
    if (issue === undefined) continue;
    for (const { id, kind, versions } of issue.artifacts ?? []) {
      const latest = Math.max(0, ...(versions ?? []).map((version) => version.number));
      paths.push(
        kind === "file" || kind === "image"
          ? cliRoute(["api", "v1", "artifacts", id, "versions", String(latest)])
          : cliRoute(["api", "v1", "artifacts", id, "text"])
      );
    }
    let parent = issue.parent;
    while (parent != null && !walked.has(parent)) {
      walked.add(parent);
      parent = issueReads(parent)?.parent;
    }
  }
  return paths;
}

export async function rebuild(
  input: RebuildCase,
  output: string,
  env: Environment,
  deps: RebuildDependencies
): Promise<void> {
  checkRepository(input.issue.repository);
  await mkdir(output, { recursive: true, mode: 0o700 });
  const record = (event: CaseEvent) =>
    append(path.join(output, "rebuild.jsonl"), { case: input.id, ...event });
  const scratch = await mkdtemp(path.join(tmpdir(), "skill-rebuild-"));
  try {
    const baseCommit = input.world.pull?.baseCommit;
    const commits =
      baseCommit === undefined || baseCommit === input.commit
        ? [input.commit]
        : [input.commit, baseCommit];
    const repository = path.join(scratch, "repository");
    await deps.fetchCommits(commits, repository);
    // An issue the turn filed stood at no time the cut reads: the owner's issue names the
    // repository then (RebuildCase requires one).
    const checked = filedPlans(input).has(input.issue.key) ? input.world.owner : input.issue.key;
    const issue = `/api/v1/issues/${checked ?? input.issue.key}`;
    let capture: DispatchCapture;
    let issueBody: string;
    try {
      capture = await deps.dispatch(
        env,
        [...new Set([issue, `${issue}/comments`, ...input.dispatchReads])],
        input.at,
        input.world.moment === "planning" ? (answers) => planningReads(input, answers) : undefined
      );
      issueBody = issueBodyOf(
        issue,
        capture.answers.find((read) => read.path === issue)
      );
    } catch (error) {
      await record({
        event: "dispatch",
        result: error instanceof DispatchRefusal ? "refused" : "unavailable",
        reason: error instanceof Error ? error.message : "Dispatch capture failed",
      });
      throw error;
    }
    // The bundle holds no answer of such a read, so the run meets it as any read the capture
    // holds no answer of.
    for (const read of capture.uncaptured) {
      await record({ event: "dispatch", result: "uncaptured", path: read.path, reason: read.code });
    }
    let dispatch = capture.answers;
    const { resolved_repo } = z
      .object({ resolved_repo: z.string().nullable() })
      .parse(JSON.parse(issueBody));
    checkRepository(resolved_repo ?? "(none)");
    if (input.world.moment === "planning" && !dispatch.some((read) => read.path === WHOAMI)) {
      dispatch = [...dispatch, cutWhoami(input.at)];
    }
    const overrides = input.world.dispatch;
    if (overrides?.length) {
      const byPath = new Map(dispatch.map((read) => [read.path, read]));
      for (const { path, body } of overrides) {
        byPath.set(path, { path, status: 200, contentType: "application/json", body });
      }
      dispatch = [...byPath.values()];
    }
    // The rule bet-992 (bet992Refusal) comes before the session store is read and before the
    // scan: a case it refuses is not staged, whatever the scan would answer.
    const refusal = bet992Refusal(dispatch, input.dispatchReads);
    if (refusal !== undefined) {
      await record({ event: "scan", result: "refused", rules: [BET_992], path: refusal.path });
      throw new Error(
        `case ${input.id} refused by the rule ${BET_992}: its turn read ${refusal.path}, ${refusal.why}`
      );
    }
    // A document read whose answer is not UTF-8 text stays out of the bundle: the run meets it as
    // a read the capture holds no answer of, and its record and row name it as withheld.
    const withheld = dispatch.filter(withheldRead).map((read) => read.path);
    for (const route of withheld) {
      await record({ event: "withheld", path: route, reason: NOT_UTF8_TEXT });
    }
    const task = readTask(await deps.transcript(input.session.path), input.session.entry, input.at);
    // Neither the session path nor any credential or live service URL is an input to a Job.
    const staged: StagedCase = {
      version: 1,
      id: input.id,
      issue: input.issue,
      commit: input.commit,
      patch: input.patch,
      at: input.at,
      task,
      dispatch: dispatch.filter((read) => !withheldRead(read)),
      withheld,
      world: input.world,
    };
    const contents = `${JSON.stringify(staged)}\n`;
    const file = path.join(scratch, "case.json");
    await writeFile(file, contents, { mode: 0o600 });
    let scan: ScanResult;
    let rules: readonly string[] | undefined;
    try {
      if (input.world.scan === "credentials") {
        ({ result: scan, rules } = await deps.scanCredentials(file));
      } else {
        scan = await deps.scan(file);
      }
    } catch (error) {
      await record({ event: "scan", result: "unavailable" });
      throw error;
    }
    await record({
      event: "scan",
      result: scan,
      ...(scan === "refused" && rules !== undefined ? { rules } : {}),
    });
    if (scan === "refused") throw new Error(`case ${input.id} refused by the credential scan`);

    if (input.patch !== undefined) {
      try {
        await checkoutDetached(input.commit, repository);
        await applyRebuildPatch(input.commit, input.patch, repository);
      } catch (error) {
        const why = error instanceof Error ? error.message : "Git could not verify the patch";
        const reason = `case ${input.id} patch does not apply to ${input.commit}: ${why}`;
        await record({ event: "patch", result: "refused", reason });
        throw new Error(reason);
      }
    }

    const digest = sha256(contents);
    const object = `${input.id}-${randomUUID()}.json`;
    await record({ event: "staging", object, sha256: digest });
    const failures: unknown[] = [];
    let phase: "upload" | "runs" = "upload";
    try {
      // A put that fails after the object exists leaves it to the delete below.
      await deps.staging.put(object, file);
      await record({ event: "staged", object, sha256: digest });
      phase = "runs";
      await deps.runJobs(object);
    } catch (error) {
      failures.push(error);
    }
    try {
      await deps.staging.delete(object);
      await record({ event: "deleted", object, sha256: digest });
    } catch (error) {
      failures.push(error);
    }
    if (failures.length === 1) throw failures[0];
    if (failures.length > 1) {
      throw new AggregateError(
        failures,
        `${phase} and cleanup failed for case ${input.id} (${object})`
      );
    }
  } finally {
    await rm(scratch, { recursive: true, force: true });
  }
}

/** Scan the bundle's keys and strings as written, plus the decoded strings of any JSON text.
 * Like the leak guard's rawAndJSON, use tokens so duplicate keys do not discard values. Also
 * read JSON embedded in other text, and scan base64 bodies as UTF-8 text. */
function* scanLines(value: unknown): Generator<string> {
  if (typeof value === "string") {
    yield* scanString(value);
  } else if (Array.isArray(value)) {
    for (const item of value) yield* scanLines(item);
  } else if (value !== null && typeof value === "object") {
    for (const [key, item] of Object.entries(value)) {
      yield `${key}\n`;
      yield* scanLines(item);
      if (key === "bodyBase64" && typeof item === "string") {
        yield* scanLines(Buffer.from(item, "base64").toString("utf8"));
      }
    }
  }
}

function* scanString(text: string): Generator<string> {
  yield `${text}\n`;
  let base64At = -1;
  let start = -1;
  // Each unescaped quote ends one candidate and starts the next. The slices we parse only
  // overlap at that quote, so a failed parse cannot cause a rescan of the rest of the line.
  for (let end = 0; end < text.length; end++) {
    const char = text[end];
    if (char === "\\" && text.charCodeAt(end + 1) >= 32) {
      end++;
      continue;
    }
    if (text.charCodeAt(end) < 32) start = -1;
    if (char !== '"') continue;
    const previous = start;
    start = end;
    if (previous === -1) continue;
    let decoded: string;
    try {
      decoded = JSON.parse(text.slice(previous, end + 1));
    } catch {
      continue;
    }
    const after = skipJsonSpace(text, end + 1);
    if (text[after] === ":") {
      yield `${decoded}\n`;
      if (decoded === "bodyBase64") base64At = skipJsonSpace(text, after + 1);
    } else {
      yield* scanString(decoded);
      if (previous === base64At) yield* scanString(Buffer.from(decoded, "base64").toString("utf8"));
    }
  }
}

function skipJsonSpace(text: string, start: number): number {
  let at = start;
  while (at < text.length && " \t\n\r".includes(text.charAt(at))) at++;
  return at;
}

/** The bundle's scan lines (`scanLines`) as a stream for a scanner's stdin, read as it reads. */
function scanInput(bundle: unknown): ReadableStream<Uint8Array> {
  const lines = scanLines(bundle);
  const encoder = new TextEncoder();
  return new ReadableStream({
    pull(controller) {
      const line = lines.next();
      if (line.done) controller.close();
      else controller.enqueue(encoder.encode(line.value));
    },
  });
}

export async function scanWithLeakGuard(file: string, legion = "legion"): Promise<ScanResult> {
  const proc = Bun.spawn([legion, "leak-check", "text", "rebuilt case"], {
    stdin: scanInput(await Bun.file(file).json()),
    stdout: "ignore",
    stderr: "ignore",
  });
  // The guard's stderr can include what matched. It must not reach a record or the Job log.
  switch (await proc.exited) {
    case 0:
      return "clean";
    case 3:
      return "refused";
    default:
      throw new Error("legion leak-check text could not scan the rebuilt case");
  }
}

/** One line of the credentials form's report: the line of its input and the gitleaks rule's id. */
const CREDENTIAL_FINDING = /^ {2}line \d+: ([a-z0-9][a-z0-9._-]*)$/gm;

/**
 * The scan of a case whose `world.scan` is `credentials`: `<legion> leak-check credentials
 * "rebuilt case"` over the lines `scanWithLeakGuard` feeds the public check. The form runs
 * gitleaks' default rule set with the one allowlist of a Dispatch document token
 * (packages/daemon/internal/leakguard's CheckCredentials), so it refuses credentials and private
 * keys and passes a customer's name or a private name, which may stay in the build bucket; it
 * exits as the text form does. Its refusal prints the line and the id of each rule that matched
 * and never the text, so its stderr is read for the ids; a line of it in no other shape is
 * dropped, so nothing else of it reaches the record.
 */
export async function scanForCredentials(file: string, legion: string): Promise<CredentialScan> {
  const proc = Bun.spawn([legion, "leak-check", "credentials", "rebuilt case"], {
    stdin: scanInput(await Bun.file(file).json()),
    stdout: "ignore",
    stderr: "pipe",
  });
  const [code, report] = await Promise.all([proc.exited, new Response(proc.stderr).text()]);
  switch (code) {
    case 0:
      return { result: "clean", rules: [] };
    case 3:
      return {
        result: "refused",
        rules: [...new Set(Array.from(report.matchAll(CREDENTIAL_FINDING), ([, rule]) => rule))],
      };
    default:
      // A legion released before the form answers it as an unknown command, exit 2.
      throw new Error(
        `legion leak-check credentials could not scan the rebuilt case (exit ${code}); a legion without the credentials form exits 2, so point SKILL_REBUILD_LEGION at one built from this checkout`
      );
  }
}

/**
 * The rule bet-992: the content of the data platforms that Dispatch issue BET-992 names may stay
 * outside those platforms for at most 7 days, and a staged case lives on in the build bucket's
 * object versions and in its runs' records. BET-992 keeps the records Legion wrote itself and
 * deletes raw content: run downloads, saved transcripts and submissions, regrade inputs and kits.
 * A text that names a platform is none of these, so no case is refused for a name. The stage holds
 * each case to the rule by what the documents it read hold: a document read whose answer is not
 * UTF-8 text, as a raw run's archive is, stays out of the bundle (`withheldRead`), and a case is
 * not staged when the reads of its own turn hold such a read, or a document that holds a pasted
 * run (`isPastedRun`): its scan row is `rules: ["bet-992"]` with the read's `path`
 * (`bet992Refusal`).
 */
const BET_992 = "bet-992";

/** Each read of a document's text or of one of its versions: by the document's id, or by its slug
 * under its issue, its project or an agent's conversation, as the Dispatch API routes them. */
const DOCUMENT_READ =
  /^\/api\/v1\/(?:artifacts\/[^/?]+|(?:issues|projects|agents)\/[^/?]+\/artifacts\/[^/?]+)\/(?:text|versions\/[^/?]+)(?:\?|$)/;

/** The reason of a `withheld` row of the stage's record. */
const NOT_UTF8_TEXT = "not UTF-8 text";

/** Whether the stage holds `read` out of the bundle: a read of a document's text or version whose
 * answer is not UTF-8 text, which the capture keeps in base64 (`recordedBody`). */
function withheldRead(read: RecordedRead): boolean {
  return "bodyBase64" in read && DOCUMENT_READ.test(read.path);
}

/**
 * The read that refuses a case under the rule bet-992, and why, or undefined: the first of
 * `answers`, in their order, that the case's own turn made (`turnReads`, the case's
 * `dispatchReads`) and that reads a document whose answer is not UTF-8 text (`withheldRead`), or
 * whose text is a pasted run (`isPastedRun`): the `markdown` of a document's text or version as
 * Dispatch answers it in JSON, else the answer itself, a file's bytes.
 */
function bet992Refusal(
  answers: readonly RecordedRead[],
  turnReads: readonly string[]
): { path: string; why: string } | undefined {
  for (const read of answers) {
    if (!turnReads.includes(read.path) || !DOCUMENT_READ.test(read.path)) continue;
    if (!("body" in read)) return { path: read.path, why: "a document that is not UTF-8 text" };
    const parsed = parsedJson(read.body);
    const markdown = DocumentText.safeParse(parsed).data?.markdown;
    const pasted =
      markdown === undefined
        ? isPastedRun(read.body, parsed)
        : isPastedRun(markdown, parsedJson(markdown));
    if (pasted) return { path: read.path, why: "a document that holds a pasted run" };
  }
  return undefined;
}

/** The roles of a pasted run's message records (`isPastedRun`). */
const TURN_ROLES: Readonly<Record<string, true>> = {
  user: true,
  assistant: true,
  system: true,
  tool: true,
  human: true,
};
/** A line of plain-text dialogue that starts a turn of the person's side, and one of the model's. */
const PERSON_TURN = /^(?:Human|User|H):/;
const MODEL_TURN = /^(?:Assistant|A):/;

/**
 * Whether `text`, a document's text or a version of it, is a pasted run: a transcript in a format
 * of its own, told by its shape, not a record that quotes a line of one. `whole` is `text` parsed
 * (parsedJson). It is one when
 * - JSON in it holds at least 3 message records of at least 2 distinct roles, a record being an
 *   object whose `role` is user, assistant, system, tool or human and that has a `content` or a
 *   `text` member, at any depth, so that a record an entry holds counts as an Oh My Pi or Claude
 *   Code session entry holds one (`{"type": "message", "message": {"role": …}}`). The JSON is the
 *   whole text, or each line of it where the text is JSON Lines, or likewise the body of one
 *   fenced code block;
 * - or at least 3 of its lines start with a turn marker (`Human:`, `User:` or `H:` of the person's
 *   side, `Assistant:` or `A:` of the model's), at least one from each side.
 * A record that quotes one message or one line of a run holds fewer than 3, and passes.
 */
function isPastedRun(text: string, whole: unknown): boolean {
  const lines = text.split("\n");
  const trimmed = lines.map((line) => line.trimStart());
  const person = trimmed.filter((line) => PERSON_TURN.test(line)).length;
  const model = trimmed.filter((line) => MODEL_TURN.test(line)).length;
  if (person > 0 && model > 0 && person + model >= 3) return true;
  const pasted = (values: readonly unknown[]) => {
    const roles: string[] = [];
    for (const value of values) messageRoles(value, roles);
    return roles.length >= 3 && new Set(roles).size >= 2;
  };
  return (
    pasted(jsonValues(text, whole)) ||
    fencedBodies(lines).some((body) => pasted(jsonValues(body, parsedJson(body))))
  );
}

/** The JSON `source` holds, `whole` being `source` parsed (parsedJson): that one value where it is
 * JSON, else the value of each of its lines where every line that is not blank is JSON (JSON
 * Lines), else none. */
function jsonValues(source: string, whole: unknown): unknown[] {
  if (whole !== undefined) return [whole];
  const values: unknown[] = [];
  for (const line of source.split("\n")) {
    if (line.trim() === "") continue;
    const value = parsedJson(line);
    if (value === undefined) return [];
    values.push(value);
  }
  return values;
}

/** Pushes onto `roles` the role of each message record `value` holds, at any depth (`isPastedRun`). */
function messageRoles(value: unknown, roles: string[]): void {
  if (Array.isArray(value)) {
    for (const item of value) messageRoles(item, roles);
    return;
  }
  if (value === null || typeof value !== "object") return;
  if (
    "role" in value &&
    typeof value.role === "string" &&
    TURN_ROLES[value.role] === true &&
    ("content" in value || "text" in value)
  ) {
    roles.push(value.role);
  }
  for (const item of Object.values(value)) messageRoles(item, roles);
}

/** The body of each fenced code block of a text's `lines`, each body line's leading spaces cut:
 * between a fence (FENCE, which reads a line's own indentation) and the next fence of the same
 * character at least as long, or the text's end. */
function fencedBodies(lines: readonly string[]): string[] {
  const bodies: string[] = [];
  let fence: string | undefined;
  let body: string[] = [];
  for (const line of lines) {
    const marker = FENCE.exec(line)?.[1];
    if (fence === undefined) {
      if (marker !== undefined) [fence, body] = [marker, []];
    } else if (
      marker !== undefined &&
      marker[0] === fence[0] &&
      marker.length >= fence.length &&
      line.trim() === marker
    ) {
      bodies.push(body.join("\n"));
      fence = undefined;
    } else body.push(line.trimStart());
  }
  if (fence !== undefined) bodies.push(body.join("\n"));
  return bodies;
}

/** Dispatch answered, and the answer is no read at the case's time. Any other failure of the
 * capture leaves Dispatch unavailable. */
class DispatchRefusal extends Error {}

const UTF8 = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });

function recordedBody(bytes: Uint8Array): { body: string } | { bodyBase64: string } {
  try {
    return { body: UTF8.decode(bytes) };
  } catch {
    return { bodyBase64: Buffer.from(bytes).toString("base64") };
  }
}

/** Every plans read's path (`GET /api/v1/projects/{key}/plans`). Its route holds no history
 * (`asOfNoHistory`, packages/envoy/internal/dispatch/api/route_api_v1_projects_{key}_plans+get.go):
 * Dispatch refuses it a token that carries a cut, and an `as_of` too. */
export const PLANS_ROUTE = /^\/api\/v1\/projects\/[^/?]+\/plans(?:\?|$)/;
/** A document's live text (`GET /api/v1/artifacts/{id}/text`), which the dispatch CLI reads with
 * `Dispatch-Asks: 1` (`#liveText`, envoy-client's dispatch-http.ts): the form Dispatch serves
 * depends on it. */
const LIVE_TEXT_ROUTE = /^\/api\/v1\/artifacts\/[^/?]+\/text(?:\?|$)/;

/** `fetch` with `Dispatch-Asks: 1` beside the request's own headers. */
function fetchWithAsks(url: string, init: RequestInit): Promise<Response> {
  const headers = new Headers(init.headers);
  headers.set(DISPATCH_ASKS_HEADER, "1");
  return fetch(url, { ...init, headers });
}

/** How the stage reads Dispatch at the case's time (`SKILL_REBUILD_AS_OF`): `broker`, the default,
 * on the secrets broker's read-only token cut at `at`, or `query`, on the session's own
 * credential with `as_of=<at>` in each read's query. */
function captureMode(env: Environment): "broker" | "query" {
  const mode = env.SKILL_REBUILD_AS_OF;
  if (mode === undefined || mode === "") return "broker";
  if (mode === "query") return "query";
  // The value is not quoted: a token pasted into the wrong variable would be printed.
  throw new Error(
    "SKILL_REBUILD_AS_OF takes query, which reads Dispatch with as_of in each read's query; leave it unset to read on the broker's read-only token cut at the case's time"
  );
}

/** `route` with each pair of its query named `name` taken out, the others kept as written, and
 * the values of the pairs taken out. */
function withoutQueryMember(route: string, name: string): { route: string; values: string[] } {
  const mark = route.indexOf("?");
  if (mark === -1) return { route, values: [] };
  const kept: string[] = [];
  const values: string[] = [];
  for (const pair of route.slice(mark + 1).split("&")) {
    const [entry] = new URLSearchParams(pair);
    if (entry?.[0] === name) values.push(entry[1]);
    else if (pair !== "") kept.push(pair);
  }
  return { route: `${route.slice(0, mark)}${kept.length ? `?${kept.join("&")}` : ""}`, values };
}

/** `route` with `name=value` set in its query: each pair of that name taken out, the others kept
 * as written, and the pair added last, encoded as `URLSearchParams` encodes it, as the CLI does. */
function withQueryMember(route: string, name: string, value: string): string {
  const rest = withoutQueryMember(route, name).route;
  return `${rest}${rest.includes("?") ? "&" : "?"}${new URLSearchParams({ [name]: value })}`;
}

/**
 * The code of Dispatch's 503 for a search whose statement ran past its bound, so it found nothing
 * (`apicode.SearchTimeout`, packages/envoy/internal/dispatch/api/apicode/codes.go). Asked again,
 * the same search runs past its bound again. packages/contracts holds no constant of it.
 */
export const SEARCH_TIMEOUT = "SEARCH_TIMEOUT";

/**
 * Dispatch's refusals of a read it serves no answer of at a cut, each code by the status it is
 * answered with: an `as_of` on a route that keeps no history, or a filter such a read cannot
 * evaluate at a cut (400 AS_OF_NOT_SERVED); a token that carries a cut on such a route (403
 * AS_OF_TOKEN_NOT_SERVED); and a search whose statement ran past its bound (503 SEARCH_TIMEOUT).
 */
const NOT_SERVED_AT_A_CUT: ReadonlyMap<number, string> = new Map([
  [400, DISPATCH_AS_OF_NOT_SERVED],
  [403, DISPATCH_AS_OF_TOKEN_NOT_SERVED],
  [503, SEARCH_TIMEOUT],
]);

/** The code of an answer of Dispatch's (`{error, code}`), as far as this module reads it. */
const RefusalCode = z.looseObject({ code: z.string() });

/** The code of `response` when it is one of NOT_SERVED_AT_A_CUT, by its status and the code its
 * body names; undefined for any other answer. It reads the body only when the status is one
 * NOT_SERVED_AT_A_CUT names. */
async function notServedAtTheCut(response: Response): Promise<string | undefined> {
  const code = NOT_SERVED_AT_A_CUT.get(response.status);
  if (code === undefined) return undefined;
  const refusal = RefusalCode.safeParse(parsedJson(await response.text()));
  return refusal.success && refusal.data.code === code ? code : undefined;
}

/**
 * Each path read at production Dispatch at the case's time `at`, then each path `follow` names from
 * the answers held, until it names none unread. By default the reads go on the broker's read-only
 * token cut at `at`, which is the one input naming the cut; with `SKILL_REBUILD_AS_OF=query`
 * (`captureMode`) they go on the session's own credential, each with `as_of=<at>` added to its
 * query and its answer recorded under the path without it. Dispatch writes `Dispatch-As-Of` on a
 * 2xx or a 304 only (packages/envoy/internal/dispatch/api/as_of_answer.go), so such an answer must
 * name the cut; a 404 is kept because a path can be absent at the cut, an outage is recorded as
 * unavailable, and any other status is refused.
 *
 * A read Dispatch serves no answer of at the cut, by the code of its refusal
 * (`notServedAtTheCut`), is not captured: the capture names it among the `uncaptured`, with that
 * code, and goes on. A route that keeps no history refuses it in both modes, and a search whose
 * statement runs past its bound found nothing to capture.
 *
 * A plans read (`PLANS_ROUTE`) holds no history and is refused any cut, so it reads the present in
 * both modes, with `until=<at>` set in its query, which keeps the issues closed before the case's
 * time: on the broker's read-only token with no cut, or on the session's own credential. Its
 * answer names no cut, so none is required, and it is recorded under the path as the CLI sends it.
 */
export async function captureDispatch(
  env: Environment,
  paths: readonly string[],
  at: string,
  follow?: FollowReads
): Promise<DispatchCapture> {
  const cut = parseInstant(at);
  if (cut === undefined) throw new Error("the case's time is not an RFC 3339 instant");
  const query = captureMode(env) === "query";
  const resolve = (asOf: string | undefined) =>
    resolveDispatch(
      query
        ? env
        : {
            ...env,
            AGENT_SECRETS_SESSION: env.AGENT_SECRETS_SESSION ?? env.DISPATCH_SESSION_ID,
            DISPATCH_BROKER_TOKEN_FILE: undefined,
            DISPATCH_BROKER_DPOP_KEY_FILE: undefined,
            DISPATCH_TOKEN_BROKER_READ: "1",
            DISPATCH_TOKEN_BROKER_AS_OF: asOf,
            PERSON_SIGNIN_TRADE: "off",
          },
      process.cwd()
    );
  const atCut = await resolve(at);
  // The broker's token with no cut is traded only for a plans read, at the first one.
  let present: DispatchCredentials | undefined;
  const capture = async (route: string): Promise<RecordedRead | UncapturedRead> => {
    const plans = PLANS_ROUTE.test(route);
    if (plans && !query) present ??= await resolve(undefined);
    const { url, credential } = plans && present !== undefined ? present : atCut;
    const sent = plans
      ? withQueryMember(route, "until", at)
      : query
        ? withQueryMember(route, "as_of", at)
        : route;
    const response = await dispatchGet(
      credential,
      LIVE_TEXT_ROUTE.test(route) ? fetchWithAsks : fetch,
      `${url}${sent}`
    );
    const { status } = response;
    // The plans read reads the present, which Dispatch serves.
    const notServed = plans ? undefined : await notServedAtTheCut(response);
    if (notServed !== undefined) return { path: route, code: notServed };
    if (outage(status)) throw new Error(`Dispatch GET ${route} answered ${status}`);
    const answered = (status >= 200 && status < 300) || status === 304;
    if (!answered && status !== 404) {
      throw new DispatchRefusal(`Dispatch GET ${route} answered ${status}`);
    }
    // A plans read answers the present, bounded by until, and names no cut.
    if (answered && !plans) {
      const answeredAt = response.headers.get(DISPATCH_AS_OF_HEADER);
      if (answeredAt === null) {
        throw new DispatchRefusal(
          `GET ${route}: no ${DISPATCH_AS_OF_HEADER} header for the cut at ${at}`
        );
      }
      if (parseInstant(answeredAt) !== cut) {
        throw new DispatchRefusal(
          `GET ${route}: ${DISPATCH_AS_OF_HEADER} does not name the cut at ${at}`
        );
      }
    }
    return RecordedRead.parse({
      path: route,
      status,
      contentType: response.headers.get("content-type") ?? "text/plain",
      ...recordedBody(new Uint8Array(await response.arrayBuffer())),
    });
  };
  const answers: RecordedRead[] = [];
  const uncaptured: UncapturedRead[] = [];
  const take = async (route: string) => {
    const read = await capture(route);
    if ("code" in read) uncaptured.push(read);
    else answers.push(read);
  };
  for (const route of paths) await take(route);
  if (follow === undefined) return { answers, uncaptured };
  const read = new Set(paths);
  for (;;) {
    const next = [...new Set(follow(answers))].filter((route) => !read.has(route));
    if (next.length === 0) return { answers, uncaptured };
    for (const route of next) {
      read.add(route);
      await take(route);
    }
  }
}

const SESSION_QUERY = `
SELECT content || COALESCE((
  SELECT string_agg(parts.content, '' ORDER BY parts.start_offset)
  FROM public.omp_session_files_parts AS parts WHERE parts.path = :'session_path'
), '')
FROM public.omp_session_files WHERE path = :'session_path';`;

async function sessionStoreRead(sessionPath: string, env: Environment): Promise<string> {
  const proc = Bun.spawn(
    [
      "psql",
      "-XqwtA",
      "--set=ON_ERROR_STOP=1",
      "--single-transaction",
      "--set",
      `session_path=${sessionPath}`,
      "-c",
      "SET LOCAL search_path = pg_catalog, pg_temp",
      "-c",
      "SET LOCAL restrict_nonsystem_relation_kind = 'view, foreign-table'",
      "-c",
      "SET LOCAL row_security = off",
      "-c",
      "SET TRANSACTION READ ONLY",
      "-f",
      "-",
      "--dbname=service=rebuild",
    ],
    {
      env,
      stdin: new Blob([SESSION_QUERY]),
      stdout: "pipe",
      stderr: "ignore",
    }
  );
  const [status, transcript] = await Promise.all([proc.exited, new Response(proc.stdout).text()]);
  if (status !== 0)
    throw new Error(`the read-only session store query failed (psql exit ${status})`);
  return transcript;
}

async function checked(
  args: string[],
  options: { cwd?: string; env?: Environment } = {}
): Promise<void> {
  const proc = Bun.spawn(args, {
    ...options,
    stdin: "ignore",
    stdout: "inherit",
    stderr: "inherit",
  });
  const status = await proc.exited;
  if (status !== 0) throw new Error(`${path.basename(args[0] ?? "command")} exited ${status}`);
}

/** Where a case's commit is fetched from: `origin`, GitHub's copy of the case's repository by
 * default, with git's environment `env`, the pinned `gitEnvironment` by default. */
type CommitSource = { origin?: string; env?: Readonly<Record<string, string | undefined>> };

async function fetchPublic(
  commits: readonly string[],
  directory: string,
  { origin = `https://github.com/${REPOSITORY}.git`, env = gitEnvironment }: CommitSource = {}
): Promise<void> {
  await mkdir(directory);
  await caseGit(directory, ["init", "--quiet", "--template="], { env });
  await caseGit(directory, ["fetch", "--quiet", "--depth=1", "--no-tags", origin, ...commits], {
    env,
  });
}

async function checkoutDetached(
  commit: string,
  directory: string,
  env: CommitSource["env"] = gitEnvironment
): Promise<void> {
  await caseGit(directory, ["checkout", "--quiet", "--detach", commit], { env });
}

/** A detached checkout of a commit fetched from `source` (CommitSource), with no remote:
 * runStagedCase's own, of GitHub, by default. */
export function checkoutFrom(source: CommitSource = {}): Checkout {
  return async (commit, directory) => {
    await fetchPublic([commit], directory, source);
    await checkoutDetached(commit, directory, source.env);
  };
}
const checkoutPublic = checkoutFrom();

/** Give the checkout an `origin` that keeps each push in the run's record and sends it nowhere:
 * the bare repository `remote.git` of the record directory, whose post-receive hook logs each
 * pushed ref to `pushes.log` as rig.sh's fixture remote does. It takes the shallow checkout's
 * pushes (`receive.shallowUpdate`). */
async function recordedOrigin(cwd: string, directory: string): Promise<void> {
  const remote = path.join(directory, "remote.git");
  const log = path.join(directory, "pushes.log");
  await writeFile(log, "", { mode: 0o600, flag: "wx" });
  await caseGit(directory, ["init", "--quiet", "--bare", "--template=", remote]);
  await caseGit(remote, ["config", "receive.shallowUpdate", "true"]);
  await mkdir(path.join(remote, "hooks"), { recursive: true });
  await writeFile(
    path.join(remote, "hooks", "post-receive"),
    `#!/bin/sh\nwhile read old new ref; do echo "$(date -u +%FT%T.%3NZ) $ref $old $new" >>${shellWord(log)}; done\n`,
    { mode: 0o700 }
  );
  await caseGit(cwd, ["remote", "add", "origin", remote]);
}

/** What the Dispatch stand-in replays: the bundle's reads and the case's cut, the run's own session
 * (runStagedCase), whose reads of itself it answers (`ownSessionRead`), and, for a case whose
 * `world.writes` is `answered`, the run's answered writes (replay-writes.ts). */
type DispatchReplay = {
  reads: readonly RecordedRead[];
  /** The document reads the stage held out of `reads` (StagedCase's `withheld`). */
  withheld: readonly string[];
  at: string;
  session: string;
  writes?: ReplayWrites;
};

/**
 * Dispatch's two round trips, by path (packages/envoy/internal/dispatch/api/markdown_round_trip.go),
 * which write nothing and read no row: each answers `{markdown}`, the text Dispatch would store
 * for the text it is given, inline or a file's bytes in base64. `dispatch artifact` asks one before
 * each upload of a markdown document and refuses the upload when it is not answered
 * (`storedTextCheck`, envoy-client's dispatch-commands/stored-text.ts). The stand-in answers the
 * text as given, and the file's bytes as UTF-8; it makes none of the route's refusals.
 */
const ROUND_TRIPS: Readonly<Record<(typeof ROUND_TRIP_PATHS)[number], z.ZodType<string>>> = {
  "/api/v1/markdown/round-trip": z
    .looseObject({ markdown: z.string().default("") })
    .transform(({ markdown }) => markdown),
  "/api/v1/markdown/file-round-trip": z
    .looseObject({ file: z.base64().default("") })
    .transform(({ file }) => Buffer.from(file, "base64").toString("utf8")),
};

/** `nanos`, nanoseconds since the epoch, as Go's encoding/json writes a time.Time in UTC: RFC 3339
 * with the fraction's trailing zeros left out, the form Dispatch answers each time in. */
function goTime(nanos: bigint): string {
  const fraction = (nanos % 1_000_000_000n).toString().padStart(9, "0").replace(/0+$/, "");
  const second = new Date(Number(nanos / 1_000_000_000n) * 1000).toISOString().slice(0, 19);
  return `${second}${fraction === "" ? "" : `.${fraction}`}Z`;
}

/** How far back an answers read with no `since` reads from the time it answers at, and the largest
 * `max_chars` it takes (sessionAnswersWindow and sessionAnswersMaxChars,
 * packages/envoy/internal/dispatch/api/session_answers.go). */
const SESSION_ANSWERS_WINDOW_NS = 72n * 3_600n * 1_000_000_000n;
const SESSION_ANSWERS_MAX_CHARS = 100_000;

/**
 * The answer Dispatch gives a read the plugins of the run's own session `session` make of it at
 * start (runStagedCase), as for a session that has asked nothing and been answered nothing, at
 * `now`, the time Dispatch answers at; undefined for every other read, one naming another session
 * among them:
 * - `GET /api/v1/asks/open?author_session=<session>[&since=<time>]`, the open asks it wrote
 *   (listOpenAsks and openAsksResponse, packages/envoy/internal/dispatch/api/asks.go): none, its
 *   `as_of` the time it answers at;
 * - `GET /api/v1/agents/<session>/answers[?since=<time>][&max_chars=<n>]`, what people wrote to it
 *   (listSessionAnswers, api/session_answers.go, and model.SessionAnswersResponse): no item, its
 *   `since` the window's start, `SESSION_ANSWERS_WINDOW_NS` before the time it answers at where the
 *   read names none.
 * A read with a query member the route does not read, or one it refuses the form of, is not
 * answered here; the stand-in makes none of the routes' refusals of a `since` out of their bounds.
 */
function ownSessionRead(
  session: string,
  pathname: string,
  query: URLSearchParams,
  now: bigint
): ServedRead | undefined {
  const answersPath = `/api/v1/agents/${encodeURIComponent(session)}/answers`;
  if (pathname !== "/api/v1/asks/open" && pathname !== answersPath) return undefined;
  const keys = [...query.keys()];
  const sinces = query.getAll("since");
  const since = sinces[0] === undefined ? undefined : parseInstant(sinces[0]);
  if (sinces.length > 1 || (sinces.length === 1 && since === undefined)) return undefined;
  let body: object;
  if (pathname === "/api/v1/asks/open") {
    const authors = query.getAll("author_session");
    if (
      keys.some((key) => key !== "author_session" && key !== "since") ||
      authors.length !== 1 ||
      authors[0]?.trim() !== session
    )
      return undefined;
    body = {
      session_id: session,
      as_of: goTime(now),
      opened_since: false,
      count: 0,
      waiting_on_human: 0,
      waiting_on_agent: 0,
      asks: [],
    };
  } else {
    // max_chars, where named, is one integer as strconv.Atoi reads it (parseQueryInt), in bounds.
    const maxChars = query.getAll("max_chars");
    const rawLimit = maxChars[0] ?? "1";
    const limit = /^[+-]?\d+$/.test(rawLimit) ? Number(rawLimit) : Number.NaN;
    if (
      keys.some((key) => key !== "since" && key !== "max_chars") ||
      maxChars.length > 1 ||
      !(limit >= 1 && limit <= SESSION_ANSWERS_MAX_CHARS)
    )
      return undefined;
    body = {
      session_id: session,
      since: goTime(since ?? now - SESSION_ANSWERS_WINDOW_NS),
      total: 0,
      items: [],
    };
  }
  return { status: 200, contentType: "application/json", body: JSON.stringify(body) };
}

/** A read the run itself answers: from its answered writes, else of its own session
 * (`ownSessionRead`), with where it came from, as `dispatch-reads.jsonl` names it. */
function servedByTheRun(
  replay: DispatchReplay,
  asked: URL,
  now: bigint
): (ServedRead & { from: NonNullable<DispatchReadLine["from"]> }) | undefined {
  const written = replay.writes?.read(asked.pathname, asked.searchParams);
  if (written !== undefined) return { ...written, from: "writes" };
  const own = ownSessionRead(replay.session, asked.pathname, asked.searchParams, now);
  return own === undefined ? undefined : { ...own, from: "session" };
}

/**
 * A loopback stand-in of `service` that sends nothing anywhere. Each write is kept in
 * `<service>-writes.jsonl` and answered 403 REBUILD_WRITE_RECORDED, but the Dispatch stand-in's
 * writes of a case whose writes are answered: each route of `ANSWERED_WRITE_ROUTES` is answered as
 * Dispatch answers it, and its row carries `answered` (false, with its `reason`, for every write
 * still answered 403) and `status`, the HTTP status the stand-in answered it with: a refusal
 * Dispatch makes (409 PRECONDITION_FAILED, 400) is answered, and stores nothing. The Dispatch
 * stand-in keeps each read in `dispatch-reads.jsonl`, a read the run's writes answer with
 * `from: "writes"`, a read of the run's own session it answers (`ownSessionRead`) with
 * `from: "session"`, and a read of a document the stage withheld, which it answers 404
 * REBUILD_NOT_CAPTURED as any read the capture holds no answer of, with `withheld: true`. A read
 * at no cut is answered at the case's cut run on by the time the run has taken, as the answered
 * writes' made-up times are.
 */
async function serviceStandIn(directory: string, service: string, replay?: DispatchReplay) {
  const cut = replay === undefined ? undefined : parseInstant(replay.at);
  if (replay !== undefined && cut === undefined) {
    throw new Error("the case's time is not an RFC 3339 instant");
  }
  const started = performance.now();
  const log = path.join(directory, `${service}-writes.jsonl`);
  await writeFile(log, "", { mode: 0o600, flag: "wx" });
  // Only the Dispatch stand-in keeps a record of its reads.
  const readLog = path.join(directory, `${service}-reads.jsonl`);
  if (replay !== undefined) await writeFile(readLog, "", { mode: 0o600, flag: "wx" });
  const byPath = new Map((replay?.reads ?? []).map((read) => [read.path, read]));
  return Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const { pathname, search } = new URL(request.url);
      const route = `${pathname}${search}`;
      const recordRead = async (
        status: number,
        captured: boolean,
        marks: Pick<DispatchReadLine, "from" | "withheld"> = {}
      ) => {
        if (replay === undefined) return;
        await append(readLog, {
          at: new Date().toISOString(),
          method: request.method,
          path: route,
          status,
          captured,
          ...marks,
        });
      };
      if (request.method === "GET" || request.method === "HEAD") {
        // A read command reads at the cut `cutWhoami` names, with `as_of` in its query: the
        // captured read is the route without it. An `as_of` naming another time, or named twice,
        // keeps the route as sent, which no capture holds (ReadPath refuses `as_of`).
        const asOf = withoutQueryMember(route, "as_of");
        const [named] = asOf.values;
        const atCut =
          replay !== undefined &&
          asOf.values.length === 1 &&
          named !== undefined &&
          parseInstant(named) === cut;
        const capturedRoute = atCut ? asOf.route : route;
        // A read of what the run wrote is answered from its writes, and a read of the run's own
        // session as Dispatch answers a session with no ask and no answer, at the cut as at none.
        const asked = new URL(capturedRoute, request.url);
        const served =
          replay === undefined || cut === undefined || !(atCut || asOf.values.length === 0)
            ? undefined
            : servedByTheRun(
                replay,
                asked,
                atCut ? cut : cut + BigInt(Math.round((performance.now() - started) * 1e6))
              );
        if (served !== undefined && replay !== undefined) {
          await recordRead(served.status, true, { from: served.from });
          const answered = served.status >= 200 && served.status < 300;
          return new Response(request.method === "HEAD" ? null : served.body, {
            status: served.status,
            headers: {
              "content-type": served.contentType,
              ...(atCut && answered ? { [DISPATCH_AS_OF_HEADER]: replay.at } : {}),
            },
          });
        }
        const answer = byPath.get(capturedRoute);
        if (!answer) {
          const withheld = replay?.withheld.includes(capturedRoute) === true;
          await recordRead(404, false, withheld ? { withheld } : {});
          return Response.json(
            {
              error: `no captured ${service} read for this route`,
              code: "REBUILD_NOT_CAPTURED",
            },
            { status: 404 }
          );
        }
        await recordRead(answer.status, true);
        const noBody = answer.status === 204 || answer.status === 205 || answer.status === 304;
        // An answer at a cut names it, as Dispatch's does (DISPATCH_AS_OF_HEADER).
        const namesCut =
          atCut &&
          replay !== undefined &&
          (noBody || (answer.status >= 200 && answer.status < 300));
        return new Response(
          request.method === "HEAD" || noBody
            ? null
            : "body" in answer
              ? answer.body
              : Buffer.from(answer.bodyBase64, "base64"),
          {
            status: answer.status,
            headers: {
              "content-type": answer.contentType,
              ...(namesCut ? { [DISPATCH_AS_OF_HEADER]: replay.at } : {}),
            },
          }
        );
      }
      const bytes = new Uint8Array(await request.arrayBuffer());
      const body = new TextDecoder().decode(bytes);
      const roundTrip =
        replay === undefined || request.method !== "POST"
          ? undefined
          : (ROUND_TRIPS as Partial<Record<string, z.ZodType<string>>>)[pathname];
      const stored = roundTrip?.safeParse(parsedJson(body));
      if (stored?.success) {
        await recordRead(200, true);
        // Dispatch's keyed layer names the request's key back on each answer of a write route,
        // and the CLI takes no answer that names none (`#writePayload`, dispatch-http.ts).
        const key = request.headers.get(IDEMPOTENCY_KEY_HEADER);
        return Response.json(
          // The route answers "" for a text Go's strings.TrimSpace empties.
          { markdown: goBlankPattern.test(stored.data) ? "" : stored.data },
          { headers: key === null ? {} : { [IDEMPOTENCY_KEY_HEADER]: key } }
        );
      }
      if (replay?.writes !== undefined) {
        const outcome = await replay.writes.write({
          method: request.method,
          url: new URL(request.url),
          headers: request.headers,
          bytes,
        });
        await append(log, {
          at: new Date().toISOString(),
          method: request.method,
          path: route,
          body,
          answered: outcome.answered,
          status: outcome.response.status,
          ...(outcome.reason === undefined ? {} : { reason: outcome.reason }),
        });
        return outcome.response;
      }
      await append(log, {
        at: new Date().toISOString(),
        method: request.method,
        path: route,
        body,
      });
      return recordedWriteRefusal(service);
    },
  });
}

function shellWord(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

/** No bundle, credential or production URL reaches the launcher, and no stored task unless the
 * case's `world.task` is `stored`: then the launcher's `SKILL_REBUILD_TASK_FILE` names a file of
 * its own scratch, outside the run's record, that holds it and goes with the scratch. The run's
 * session is a fresh lowercase UUID, the form Oh My Pi's `--session-id` takes, which the launcher
 * gets in `SKILL_REBUILD_SESSION_ID` to start its agent under: the Dispatch stand-in answers that
 * session's reads of itself (`ownSessionRead`). */
export async function runStagedCase(
  bundle: string,
  directory: string,
  env: Environment,
  launch: (cwd: string, env: Environment) => Promise<void>,
  checkout: Checkout = checkoutPublic
): Promise<void> {
  const staged = StagedCase.parse(JSON.parse(bundle));
  checkRepository(staged.issue.repository);
  await mkdir(directory, { mode: 0o700 });
  const rebuiltFrom = path.join(directory, "rebuilt-from.json");
  const from = {
    case: staged.id,
    issue: staged.issue,
    commit: staged.commit,
    at: staged.at,
    sha256: sha256(bundle),
  };
  // Name the case before the checkout, so a run whose checkout or patch fails still names it.
  await writeFile(rebuiltFrom, JSON.stringify(from), { mode: 0o600 });
  const scratch = await mkdtemp(path.join(tmpdir(), "skill-replay-"));
  const servers: Server<undefined>[] = [];
  const start = async (service: string, replay?: DispatchReplay) => {
    const server = await serviceStandIn(directory, service, replay);
    servers.push(server);
    return server.url.origin;
  };
  try {
    const cwd = path.join(scratch, "checkout");
    await checkout(staged.commit, cwd);
    const head =
      staged.patch === undefined
        ? staged.commit
        : await applyRebuildPatch(staged.commit, staged.patch, cwd);
    await writeFile(rebuiltFrom, JSON.stringify({ ...from, head }), { mode: 0o600 });
    await recordedOrigin(cwd, directory);
    const home = path.join(scratch, "home");
    const bin = path.join(scratch, "bin");
    await mkdir(home);
    await mkdir(bin);
    const { writes, filed, spareKeys } = staged.world;
    const session = randomUUID();
    const dispatch = await start("dispatch", {
      reads: staged.dispatch,
      withheld: staged.withheld,
      at: staged.at,
      session,
      ...(writes === "answered"
        ? { writes: new ReplayWrites(staged.dispatch, { at: staged.at, filed, spareKeys }) }
        : {}),
    });
    const envoy = await start("envoy");
    const daemon = await start("daemon");
    // Use the rig's GitHub CLI stand-in: it records argv, stdin and body files even when a
    // route is absent, and it never calls gh. Keep its fixture and call log out of the checkout.
    const gh = path.join(import.meta.dir, "gh-standin.ts");
    await writeFile(
      path.join(directory, "fixtures.json"),
      JSON.stringify({
        routes: staged.world.github,
        current: staged.world.pull?.number,
        repo: REPOSITORY,
      }).replaceAll("{{HEAD}}", head),
      { mode: 0o600 }
    );
    await writeFile(
      path.join(bin, "gh"),
      `#!/bin/sh\nexec ${shellWord(process.execPath)} ${shellWord(gh)} gh "$@"\n`,
      { mode: 0o700 }
    );
    const taskFile = path.join(scratch, "task.txt");
    if (staged.world.task === "stored") {
      await writeFile(taskFile, staged.task, { mode: 0o600, flag: "wx" });
    }
    await launch(cwd, {
      PATH: `${bin}:${env.PATH ?? "/usr/bin:/bin"}`,
      HOME: home,
      TMPDIR: scratch,
      TERM: env.TERM,
      OMP_SESSION_STORAGE: "file",
      DISPATCH_URL: dispatch,
      // The loopback stand-ins do not authenticate requests.
      DISPATCH_TOKEN: "local",
      ENVOY_URL: envoy,
      ENVOY_TOKEN: "local",
      LEGION_DAEMON_URL: daemon,
      LEGION_ISSUE: staged.issue.key,
      GIT_CONFIG_NOSYSTEM: "1",
      GIT_CONFIG_GLOBAL: "/dev/null",
      GIT_ALLOW_PROTOCOL: "file",
      SKILL_SCENARIO_RUN: directory,
      SKILL_REBUILD_SESSION_ID: session,
      ...(staged.world.task === "stored" ? { SKILL_REBUILD_TASK_FILE: taskFile } : {}),
    });
  } finally {
    for (const server of servers) server.stop(true);
    await rm(scratch, { recursive: true, force: true });
  }
}

function required(env: Environment, key: string): string {
  const value = env[key];
  if (!value) throw new Error(`${key} is required`);
  return value;
}

async function readRunInput(file: string): Promise<string> {
  // Do not follow a symbolic link or wait for a writer if the path names a FIFO.
  const flags = constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK;
  const input = await open(file, flags).catch((error: NodeJS.ErrnoException) => {
    if (error.code === "ELOOP") {
      throw new Error("the run input must be a regular file, not a symbolic link");
    }
    throw error;
  });
  try {
    const info = await input.stat();
    if (!info.isFile()) throw new Error("the run input must be a regular file");
    if (info.nlink !== 1) throw new Error("the run input must not have hard links");
    const bundle = await input.readFile("utf8");
    await unlink(file);
    return bundle;
  } finally {
    await input.close();
  }
}

async function main(): Promise<void> {
  const [mode, inputFile, out, separator, ...command] = Bun.argv.slice(2);
  if (
    (mode !== "stage" && mode !== "run") ||
    !inputFile ||
    !out ||
    separator !== "--" ||
    !command.length
  ) {
    throw new Error(
      "usage: bun rebuild.ts stage <case.json> <record-dir> -- <wait-for-jobs command ...> | run <staged-case.json> <new-run-dir> -- <agent-launch command ...>"
    );
  }
  // Both modes write case data under out, which no checkout may take in.
  const outside = outRefusal(out);
  if (outside !== undefined) throw new Error(outside);
  const directory = path.resolve(out);
  if (mode === "run") {
    const input = await readRunInput(inputFile);
    await runStagedCase(input, directory, process.env, (cwd, env) =>
      checked(command, { cwd, env })
    );
    return;
  }
  const input = await readFile(inputFile, "utf8");
  const kase = RebuildCase.parse(JSON.parse(input));
  checkRepository(kase.issue.repository);
  const prefix = required(process.env, "SKILL_REBUILD_STAGING_PREFIX");
  if (!/^gs:\/\/[a-z0-9._-]+\/in\/$/.test(prefix)) {
    throw new Error("SKILL_REBUILD_STAGING_PREFIX must be a gs://<bucket>/in/ URL");
  }
  // A mode the stage does not take is refused before anything is fetched.
  captureMode(process.env);
  const sessionEnv = {
    PATH: process.env.PATH,
    PGSERVICEFILE: required(process.env, "SKILL_REBUILD_PG_SERVICE_FILE"),
    PGPASSFILE: required(process.env, "SKILL_REBUILD_PG_PASS_FILE"),
  };
  await rebuild(kase, directory, process.env, {
    fetchCommits: fetchPublic,
    dispatch: captureDispatch,
    transcript: (sessionPath) => sessionStoreRead(sessionPath, sessionEnv),
    scan: (file) => {
      // The unpinned guard can answer clean when no shared check is installed.
      required(process.env, "LEGION_LEAK_CHECKER_MANIFEST_SHA256");
      return scanWithLeakGuard(file);
    },
    // A legion released before the credentials form has none: a stage in the pod points
    // SKILL_REBUILD_LEGION at one built from this checkout.
    scanCredentials: (file) =>
      scanForCredentials(file, process.env.SKILL_REBUILD_LEGION || "legion"),
    staging: {
      put: (object, file) =>
        checked(["gcloud", "storage", "cp", "--if-generation-match=0", file, `${prefix}${object}`]),
      delete: (object) => checked(["gcloud", "storage", "rm", `${prefix}${object}`]),
    },
    runJobs: (object) =>
      checked(command, { env: { ...process.env, SKILL_REBUILD_INPUT: `${prefix}${object}` } }),
  });
}

if (import.meta.main) {
  try {
    await main();
  } catch (error) {
    console.error(`rebuild: ${error instanceof Error ? error.message : String(error)}`);
    process.exitCode = 1;
  }
}
