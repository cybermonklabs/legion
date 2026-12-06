#!/usr/bin/env bun
import { createHash, randomUUID } from "node:crypto";
import { constants } from "node:fs";
import { lstat, mkdir, mkdtemp, open, readFile, rm, unlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { DISPATCH_AS_OF_TOKEN_NOT_SERVED } from "@legion/contracts/dispatch-api-constants";
import {
  DISPATCH_AS_OF_HEADER,
  DISPATCH_AS_OF_NOT_SERVED,
  DISPATCH_ASKS_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import { outage } from "@legion/contracts/http-status";
import { isCut } from "@legion/envoy-client/dispatch-config";
import type { Server } from "bun";
import { z } from "zod";
import { BET_992, bet992Refusal, withheldRead } from "./bet-992";
import {
  BLOCK_SCHEMA_FILE,
  BLOCK_SCHEMA_ROUTE,
  blockSchemaRead,
  stagedBlockSchema,
} from "./block-schema";
import { applyRebuildPatch, caseGit, gitEnvironment } from "./case-patch";
import {
  buildDispatchBlocks,
  type DispatchBlocks,
  KEPT_PARSERS,
  keptDispatchBlocks,
} from "./dispatch-blocks";
import {
  append,
  dispatchReplayStandIn,
  keptWrite,
  notCapturedRead,
  withoutQueryMember,
} from "./dispatch-replay";
import { parsedJson } from "./json-text";
import { CapturedRead, ReadPath, type StandInFault } from "./owner-cases-contracts";
import {
  caseKeys,
  DispatchRefusal,
  filedPlans,
  issueBodyOf,
  PLANS_ROUTE,
  planningReads,
  plansAtTheCut,
} from "./planning-capture";
import {
  type DispatchCredentials,
  dispatchGet,
  outRefusal,
  parseInstant,
  resolveDispatch,
} from "./production-dispatch";
import { ReplayWrites } from "./replay-writes";
import { commitId, GhRoute, issueKey, nonEmpty, type ParserBuilt } from "./scored-runs-contracts";
import { SessionEntry } from "./transcript";

const REPOSITORY = "cybermonklabs/legion";
const ScratchName = z.string().regex(/^[A-Za-z0-9][A-Za-z0-9_-]*$/);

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

/** Issue keys, at least one, each named once, else refused with `message`. */
function eachOnce(message: string) {
  return z
    .array(issueKey)
    .nonempty()
    .refine((keys) => new Set(keys).size === keys.length, { message });
}

/** The members every moment's world takes (CaseWorld). */
const WORLD_MEMBERS = {
  role: z.enum(CASE_ROLES),
  steps: z.array(nonEmpty).nonempty(),
  /** `stored` hands the launcher the stored task text (`runStagedCase`); absent hands it none. */
  task: z.literal("stored").optional(),
  /** The one fact a rebuilt case changed, in one sentence: data for the judge's input. */
  fact: nonEmpty.optional(),
  /** The issue whose architect the owner is, where that is not `issue.key`. */
  owner: issueKey.optional(),
  /** The issues whose first plan the real turn wrote; `[issue.key]` when absent. */
  plans: eachOnce("world.plans must name each issue once").optional(),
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
  spareKeys: eachOnce("world.spareKeys must name each key once").optional(),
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
};

const CaseMoment = z.enum(CASE_MOMENTS);

/** A member a world requires at every moment but planning, refused naming it where it is absent. */
const requiredButAtPlanning = (member: string) => (issue: z.core.$ZodRawIssue) =>
  issue.code === "invalid_type" && issue.input === undefined
    ? `world.${member} is required at every moment but planning`
    : undefined;

/** The members a world requires at every moment but planning: an owner's turn before its first
 * plan has no pull request yet. */
const PULL_MEMBERS = {
  pull: z.strictObject(
    {
      number: z.number().int().positive(),
      base: nonEmpty,
      baseCommit: commitId,
      head: nonEmpty,
    },
    { error: requiredButAtPlanning("pull") }
  ),
  anchors: z.array(nonEmpty, { error: requiredButAtPlanning("anchors") }).nonempty(),
};

/** The refusal of a world's members its moment does not take, naming each and the moment, and
 *  the moments that take it (CaseWorld's variants). */
function memberRefusal(issue: z.core.$ZodRawIssue): string | undefined {
  if (issue.code !== "unrecognized_keys") return undefined;
  const { moment } = z.looseObject({ moment: z.unknown() }).parse(issue.input);
  return issue.keys
    .map((key) => {
      const takers = WORLDS.filter((world) => Object.hasOwn(world.shape, key)).flatMap(
        (world) => world.shape.moment.options
      );
      return takers.length === 0
        ? `world.${key} is no member of a case's world`
        : `world.${key} is not valid at the ${moment} moment, only at ${takers.join(", ")}`;
    })
    .join("; ");
}

/** An owner's turn just before it wrote the first version of its issue's plan: no pull request
 * and no anchors yet, and the members only such a turn takes. */
const PlanningWorld = z.strictObject(
  {
    ...WORLD_MEMBERS,
    moment: CaseMoment.extract(["planning"]),
    /** The issues the real turn sent a write to, each once: an upload or an edit of a document, a
     * comment, a filing under it, an approval request, a change of its status or of a field. An
     * issue the turn filed is one of `filed`, never of these. The planning capture reads each at
     * the cut as it reads an issue of `plans` (planning-capture.ts planningReads). */
    wrote: eachOnce("world.wrote must name each issue once").optional(),
    /** `credentials` has the stage scan the case for credentials and private keys alone, by
     * gitleaks' default rules and the rule of Dispatch's agent token (`scanForCredentials`);
     * absent runs the public leak check, as for every other case. Every case is held to the rule
     * bet-992 first (bet-992.ts). */
    scan: z.literal("credentials").optional(),
    /** The cybermonklabs/legion commit production Dispatch served at the case's time: the stage
     * stages the case's block schema from it, and a run builds its Dispatch parser at it
     * (runStagedCase), while the owner still works in a checkout of `commit`. Absent, both come
     * from `commit`. */
    served: commitId.optional(),
  },
  { error: memberRefusal }
);

/** An owner's turn at a notice: a pull request, its anchors, and the issue's phase. */
const NoticeWorld = z.strictObject(
  {
    ...WORLD_MEMBERS,
    ...PULL_MEMBERS,
    moment: CaseMoment.extract(["notice"]),
    phase: z.enum(["retro", "merging"]).optional(),
  },
  { error: memberRefusal }
);

/** An owner's turn at every other moment: a pull request and its anchors. */
const PullWorld = z.strictObject(
  {
    ...WORLD_MEMBERS,
    ...PULL_MEMBERS,
    moment: CaseMoment.exclude(["planning", "notice"]),
  },
  { error: memberRefusal }
);

const WORLDS = [PlanningWorld, NoticeWorld, PullWorld] as const;

/** A case's world, by its moment: each moment's world holds the members that moment takes and no
 * other, so a planning world holds no pull request and every other world holds one, and a member
 * its moment does not take is refused naming it and the moment (memberRefusal). */
export const CaseWorld = z
  .discriminatedUnion("moment", WORLDS, {
    error: (issue) =>
      issue.code === "invalid_union"
        ? `world.moment must be one of ${CASE_MOMENTS.join(", ")}`
        : undefined,
  })
  .superRefine((world, context) => {
    const { filed, spareKeys } = world;
    if (spareKeys?.some((key) => filed?.includes(key))) {
      context.addIssue({
        code: "custom",
        path: ["spareKeys"],
        message: "world.spareKeys must hold no key of world.filed",
      });
    }
    if (world.moment === "planning" && world.wrote?.some((key) => filed?.includes(key))) {
      context.addIssue({
        code: "custom",
        path: ["wrote"],
        message: "world.wrote must hold no key of world.filed",
      });
    }
  });
export type CaseWorld = z.infer<typeof CaseWorld>;

/** The commit production Dispatch served at the case's time, which only a planning world names
 * (`served`): the one the stage stages the case's block schema from and a run builds its Dispatch
 * parser at; undefined where the world names none, and both come from the case's commit. */
export function servedCommit(world: CaseWorld): string | undefined {
  return world.moment === "planning" ? world.served : undefined;
}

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

/** The Job's trusted step reads `task` to check the case's role and moment against its row;
 * `runStagedCase` hands it to the launcher only when `world.task` is `stored`. `withheld` names
 * each read the stage held out of `dispatch` under the rule bet-992 (bet-992.ts withheldRead),
 * which the replay answers as uncaptured and logs as withheld. `dispatch` holds the case's block
 * schema as the answer of `GET /api/v1/schema/blocks` (block-schema.ts): the case's own read of
 * that route, else the schema file at `world.served` where the world names it, the commit the run
 * builds its parser at, else at `commit`; a bundle staged before the stage put it there holds
 * none, and its replay takes the schema its parser's build embeds. */
export const StagedCase = z.strictObject({
  version: z.literal(1),
  id: ScratchName,
  issue: RebuildCase.shape.issue,
  commit: RebuildCase.shape.commit,
  patch: RebuildCase.shape.patch,
  at: RebuildCase.shape.at,
  task: z.string().min(1),
  dispatch: z.array(CapturedRead),
  withheld: z.array(ReadPath).default([]),
  world: CaseWorld,
});
export type StagedCase = z.infer<typeof StagedCase>;

export type Environment = Readonly<Record<string, string | undefined>>;
/** Makes a detached checkout of `commit` in `directory`, a repository of its own with no remote. */
export type Checkout = (commit: string, directory: string) => Promise<void>;
type ScanResult = "clean" | "refused";
/** The credentials form's answer (`scanForCredentials`): on a refusal, the ids of the rules that
 * matched, and never the text they matched. */
type CredentialScan = { result: ScanResult; rules: readonly string[] };
type Staging = {
  put: (object: string, file: string) => Promise<void>;
  delete: (object: string) => Promise<void>;
};

/** The reads a capture goes on to make, from the answers it holds so far: every path wanted, read
 * or not. The capture reads each one it has not read and asks again, until nothing is new. */
type FollowReads = (answers: readonly CapturedRead[]) => readonly string[];

/** A read Dispatch serves no answer of at the case's time (`notServedAtTheCut`): its path as the
 * CLI sends it, and the code of Dispatch's refusal. */
type UncapturedRead = { path: string; code: string };

/** What a capture holds: each answer Dispatch gave at the case's time, and each read it served no
 * answer of then, both in the order read. */
type DispatchCapture = { answers: CapturedRead[]; uncaptured: UncapturedRead[] };

type RebuildDependencies = {
  fetchCommits: (commits: readonly string[], directory: string) => Promise<void>;
  /** The block schema file at `commit` (block-schema.ts BLOCK_SCHEMA_FILE), as text, from
   *  `directory`, the repository `fetchCommits` fetched the commit into (`git show`). */
  blockSchema: (commit: string, directory: string) => Promise<string>;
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
 * answer of at the case's time is an `uncaptured` row, its reason the code of that refusal; a plans
 * read the stage served in part (planning-capture.ts `plansAtTheCut`) is a `partial` row naming each member it left out
 * whose time the capture cannot read; a read the stage holds out of the bundle is a `withheld` row
 * (bet-992.ts withheldRead), its reason why. A scan row's `rules` are the ids of the credentials
 * form's rules that matched (`scanForCredentials`), and no other name: a refusal under the rule
 * bet-992 is a scan row of its own, `policy: "bet-992"` with the read that refused the case
 * (bet-992.ts bet992Refusal). */
type CaseEvent =
  | { event: "dispatch"; result: "refused" | "unavailable"; reason: string }
  | { event: "dispatch"; result: "uncaptured"; path: string; reason: string }
  | { event: "dispatch"; result: "partial"; path: string; leftOut: readonly string[] }
  | { event: "withheld"; path: string; reason: string }
  | { event: "patch"; result: "refused"; reason: string }
  | { event: "scan"; result: ScanResult | "unavailable"; rules?: readonly string[] }
  | { event: "scan"; result: "refused"; policy: typeof BET_992; path: string }
  | { event: "staging" | "staged" | "deleted"; object: string; sha256: string };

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
function cutWhoami(at: string): CapturedRead {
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
    // The case's commit, the pull's base and the commit Dispatch served, each where the world names
    // it and each once.
    const served = servedCommit(input.world);
    const commits = [
      ...new Set([
        input.commit,
        ...(input.world.moment === "planning" ? [] : [input.world.pull.baseCommit]),
        ...(served === undefined ? [] : [served]),
      ]),
    ];
    const repository = path.join(scratch, "repository");
    await deps.fetchCommits(commits, repository);
    // An issue the turn filed stood at no time the cut reads: the owner's issue names the
    // repository then (RebuildCase requires one).
    const checked = filedPlans(input).has(input.issue.key)
      ? caseKeys(input).owner
      : input.issue.key;
    const issue = `/api/v1/issues/${checked}`;
    let capture: DispatchCapture;
    let issueBody: string;
    let dispatch: CapturedRead[];
    const partial: { path: string; leftOut: readonly string[] }[] = [];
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
      dispatch = capture.answers.map((read) => {
        const served = plansAtTheCut(read, input.at);
        if (served.leftOut.length > 0) partial.push({ path: read.path, leftOut: served.leftOut });
        return served.read;
      });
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
    for (const { path: route, leftOut } of partial) {
      await record({ event: "dispatch", result: "partial", path: route, leftOut });
    }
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
    // The case's block schema, which the replay's answered writes are refused on and a run's read
    // of Dispatch's schema route is answered with (block-schema.ts): the case's own read of that
    // route where it holds one, which only an override can be, since the route keeps no history
    // and the capture refuses it; else the schema file at the commit production Dispatch served at
    // the case's time where the world names it (`world.served`), the one the run builds its parser
    // at, and at the case's commit where it does not. The bundle holds it, so the run reads no git
    // for it; one that holds no block schema refuses the case.
    if (!dispatch.some((read) => read.path === BLOCK_SCHEMA_ROUTE)) {
      dispatch = [
        ...dispatch,
        blockSchemaRead(await deps.blockSchema(served ?? input.commit, repository)),
      ];
    }
    stagedBlockSchema(dispatch);
    // The rule bet-992 (bet-992.ts) comes before the session store is read and before the scan: a
    // case it refuses is not staged, whatever the scan would answer.
    const refusal = bet992Refusal(dispatch, input.dispatchReads);
    if (refusal !== undefined) {
      await record({ event: "scan", result: "refused", policy: BET_992, path: refusal.path });
      throw new Error(
        `case ${input.id} refused by the rule ${BET_992}: its turn read ${refusal.path}, ${refusal.why}`
      );
    }
    // A read the rule holds out of the bundle: the run meets it as a read the capture holds no
    // answer of, and its record and row name it as withheld.
    const withheld = new Map<string, string>();
    for (const read of dispatch) {
      const reason = withheldRead(read);
      if (reason === undefined) continue;
      withheld.set(read.path, reason);
      await record({ event: "withheld", path: read.path, reason });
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
      dispatch: dispatch.filter((read) => !withheld.has(read.path)),
      withheld: [...withheld.keys()],
      world: input.world,
    };
    const contents = `${JSON.stringify(staged)}\n`;
    const file = path.join(scratch, "case.json");
    await writeFile(file, contents, { mode: 0o600 });
    let scan: ScanResult;
    let rules: readonly string[] | undefined;
    try {
      if (input.world.moment === "planning" && input.world.scan === "credentials") {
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

/** The last line of the credentials form's refusal: the id of every rule that matched, each once,
 * joined by commas, however many findings the lines above it show. */
const CREDENTIAL_RULES = /^ {2}rules: ([a-z0-9][a-z0-9._-]*(?:,[a-z0-9][a-z0-9._-]*)*)$/m;

/**
 * The scan of a case whose `world.scan` is `credentials`: `<legion> leak-check credentials
 * "rebuilt case"` over the lines `scanWithLeakGuard` feeds the public check. The form runs
 * gitleaks' default rule set and one rule of its own, for Dispatch's agent token, with the
 * allowlists of a Dispatch document token, a personal token's id and an SSH key's fingerprint
 * (packages/daemon/internal/leakguard's CheckCredentials), so
 * it refuses credentials and private keys and passes a customer's name or a private name, which
 * may stay in the build bucket; it exits as the text form does. Its refusal prints the line and
 * the id of each rule that matched, to 40 lines, and a last line that names every rule that
 * matched (CREDENTIAL_RULES), never the text. Its stderr is read for that line alone, so nothing
 * else of it reaches the record; a refusal without it is a form this stage cannot read.
 */
export async function scanForCredentials(file: string, legion: string): Promise<CredentialScan> {
  const proc = Bun.spawn([legion, "leak-check", "credentials", "rebuilt case"], {
    stdin: scanInput(await Bun.file(file).json()),
    stdout: "ignore",
    stderr: "pipe",
  });
  const [code, report] = await Promise.all([proc.exited, new Response(proc.stderr).text()]);
  const rules = code === 3 ? CREDENTIAL_RULES.exec(report)?.[1]?.split(",") : [];
  if ((code === 0 || code === 3) && rules !== undefined) {
    return { result: code === 0 ? "clean" : "refused", rules };
  }
  throw new Error(
    `legion leak-check credentials could not scan the rebuilt case (exit ${code}${code === 3 ? ", and no line of the rules that matched" : ""}); a legion without the credentials form exits 2, so point SKILL_REBUILD_LEGION at one built from this checkout`
  );
}

const UTF8 = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });

function recordedBody(bytes: Uint8Array): { body: string } | { bodyBase64: string } {
  try {
    return { body: UTF8.decode(bytes) };
  } catch {
    return { bodyBase64: Buffer.from(bytes).toString("base64") };
  }
}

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
 * A plans read (planning-capture.ts `PLANS_ROUTE`) holds no history and is refused any cut, so it
 * reads the present in both modes, with `until=<at>` set in its query, which keeps the issues
 * closed before the case's time: on the broker's read-only token with no cut, or on the session's
 * own credential. Its answer names no cut, so none is required, and it is recorded under the path
 * as the CLI sends it; the stage then leaves out of it what was recorded after the cut
 * (planning-capture.ts `plansAtTheCut`).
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
  const capture = async (route: string): Promise<CapturedRead | UncapturedRead> => {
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
    return CapturedRead.parse({
      path: route,
      status,
      contentType: response.headers.get("content-type") ?? "text/plain",
      ...recordedBody(new Uint8Array(await response.arrayBuffer())),
    });
  };
  const answers: CapturedRead[] = [];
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
  options: { cwd?: string; env?: Environment; signal?: AbortSignal } = {}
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

/** Where a case's commits are fetched from, its own and the one Dispatch served (`world.served`):
 * `origin`, GitHub's copy of the case's repository by default, with git's environment `env`, the
 * pinned `gitEnvironment` by default. */
type CommitSource = { origin?: string; env?: Readonly<Record<string, string | undefined>> };

const PUBLIC_ORIGIN = `https://github.com/${REPOSITORY}.git`;

async function fetchPublic(
  commits: readonly string[],
  directory: string,
  { origin = PUBLIC_ORIGIN, env = gitEnvironment }: CommitSource = {}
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

/** A loopback stand-in of `service`, Envoy or the daemon, that sends nothing anywhere: each read
 * answers 404 REBUILD_NOT_CAPTURED, as a read the capture holds no answer of, and each write is
 * kept in `<service>-writes.jsonl` and answered 403 REBUILD_WRITE_RECORDED (`keptWrite`). */
async function recordingStandIn(directory: string, service: string) {
  const log = path.join(directory, `${service}-writes.jsonl`);
  await writeFile(log, "", { mode: 0o600, flag: "wx" });
  return Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      if (request.method === "GET" || request.method === "HEAD") return notCapturedRead(service);
      return keptWrite(log, service, request, await request.text());
    },
  });
}

/** `directory`'s `.omp`, or the `.omp` of the nearest directory above it that holds one, or
 * undefined where none does, as rig.sh's `omp_ancestor` reads it for the rig's work directory. Oh
 * My Pi reads a `.omp` in any directory from a session's cwd up to `/` as that project's
 * configuration, past the session's HOME, so a `.omp` above the owner's checkout (the operator's
 * own ~/.omp, where TMPDIR is under the home) gives the run the operator's plugins. */
async function ompAncestor(directory: string): Promise<string | undefined> {
  for (let dir = path.resolve(directory); ; dir = path.dirname(dir)) {
    const omp = path.join(dir, ".omp");
    if (
      await lstat(omp).then(
        () => true,
        () => false
      )
    )
      return omp;
    if (dir === path.dirname(dir)) return undefined;
  }
}

function shellWord(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

/** Where a run's Dispatch parser (dispatch-blocks.ts) comes from: `checkout`, a checkout of
 * `commit`, the commit production Dispatch served at the case's time where the case's world names
 * it (`world.served`), in a checkout of its own, else the case's own, in the case's checkout before
 * its patch (runStagedCase). */
export type CaseParser = (checkout: string, commit: string) => DispatchBlocks;

/** The parser a run builds, kept in `directory` (dispatch-blocks.ts keptDispatchBlocks):
 * dispatch-blocks.go built in the envoy module of the checkout of the parser's commit (CaseParser),
 * at that commit, by the first run of that commit, which each later run of it opens. */
export function keptParsers(directory: string): CaseParser {
  return (checkout, commit) =>
    keptDispatchBlocks(directory, commit, (binary) =>
      buildDispatchBlocks(path.join(checkout, "packages", "envoy"), commit, binary)
    );
}

/** No bundle, credential or production URL reaches the launcher, and no stored task unless the
 * case's `world.task` is `stored`: then the launcher's `SKILL_REBUILD_TASK_FILE` names a file of
 * its own scratch, outside the run's record, that holds it and goes with the scratch. The run's
 * session is a fresh lowercase UUID, the form Oh My Pi's `--session-id` takes, which the launcher
 * gets in `SKILL_REBUILD_SESSION_ID` to start its agent under: the Dispatch stand-in answers that
 * session's reads of itself (dispatch-replay.ts). The launcher's cwd, the case's checkout, is
 * refused where it or a directory above it holds a `.omp` (`ompAncestor`). A case whose writes are
 * answered has its Dispatch parser built from the commit its block schema is staged from: the one
 * production Dispatch served at the case's time where the case's world names it (`world.served`),
 * checked out with `checkout` into a directory of its own in the run's scratch, which goes once the
 * parser is built, or else the case's commit, in its checkout before the patch changes it; or the
 * parser is taken from where an earlier run of that commit kept it (`parse`, keptParsers, by
 * default in KEPT_PARSERS): a commit the program does not build against, one where no form of its
 * glue or of its docs glue matches what the commit declares among them, fails the run with the
 * build's error, and a parser that names another commit than the one asked for, wherever `parse`
 * took it from (a build kept, SKILL_SCENARIOS_DISPATCH_BLOCKS, a test's), fails the run naming
 * both before the owner starts, a rig error, never a fall back to another commit's parser.
 * rebuilt-from.json names the commit the parser was built from as `parser`, the form of its glue
 * as `glue` and the form of its docs glue as `docsGlue` (ParserBuilt), which the run answers too
 * (undefined for a case whose writes are not answered). A bundle that holds no block schema,
 * staged before the stage put one in, is run with the schema its parser's build embeds as its read
 * of the schema route, which the stand-in answers that read with and its answered writes take
 * (block-schema.ts), one reads list for both. A fault of the Dispatch stand-in's while it answers
 * the owner, a call of the case's parser that fails among them (dispatch-replay.ts `onFault`),
 * ends the owner's session at once (`launch`'s signal aborts) and fails the run naming the call
 * and the error, a rig error, whatever the session then did. */
export async function runStagedCase(
  bundle: string,
  directory: string,
  env: Environment,
  launch: (cwd: string, env: Environment, signal: AbortSignal) => Promise<void>,
  {
    checkout = checkoutPublic,
    parse = keptParsers(KEPT_PARSERS),
  }: { checkout?: Checkout; parse?: CaseParser } = {}
): Promise<ParserBuilt | undefined> {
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
  const origin = (server: Server<undefined>) => {
    servers.push(server);
    return server.url.origin;
  };
  try {
    const cwd = path.join(scratch, "checkout");
    await checkout(staged.commit, cwd);
    const { writes, filed, spareKeys } = staged.world;
    // The parser's commit is the one production Dispatch served at the case's time where the world
    // names it, built in a checkout of its own that goes once the parser is built, so the owner's
    // TMPDIR holds the case's checkout alone; else the case's own, in its checkout before the patch.
    const served = servedCommit(staged.world);
    const parsedAt = served ?? staged.commit;
    let parser: DispatchBlocks | undefined;
    if (writes === "answered" && parsedAt === staged.commit) {
      parser = parse(cwd, parsedAt);
    } else if (writes === "answered") {
      const servedCheckout = path.join(scratch, "served");
      await checkout(parsedAt, servedCheckout);
      parser = parse(servedCheckout, parsedAt);
      await rm(servedCheckout, { recursive: true, force: true });
    }
    if (parser !== undefined && parser.commit !== parsedAt) {
      throw new Error(
        `the replay's Dispatch parser ${parser.binary} was built from ${parser.commit}, not from ${parsedAt}, the commit the run asked for (${served === undefined ? "the case's own" : "the one production Dispatch served at the case's time, world.served"}): a run takes no other commit's parser`
      );
    }
    const built: ParserBuilt | undefined =
      parser === undefined
        ? undefined
        : { parser: parser.commit, glue: parser.glue, docsGlue: parser.docsGlue };
    const head =
      staged.patch === undefined
        ? staged.commit
        : await applyRebuildPatch(staged.commit, staged.patch, cwd);
    await writeFile(rebuiltFrom, JSON.stringify({ ...from, head, ...built }), { mode: 0o600 });
    const omp = await ompAncestor(cwd);
    if (omp !== undefined) {
      throw new Error(
        `the case's checkout ${cwd} is under ${omp}: Oh My Pi reads that .omp as the configuration of the owner's cwd, so the run would load its plugins and not its label's; give a TMPDIR with no .omp in it or above it`
      );
    }
    await recordedOrigin(cwd, directory);
    const home = path.join(scratch, "home");
    const bin = path.join(scratch, "bin");
    await mkdir(home);
    await mkdir(bin);
    const session = randomUUID();
    // The stand-in's first fault ends the owner's session at once, and the run with it.
    const stop = new AbortController();
    const faults: StandInFault[] = [];
    // The reads the stand-in answers and the answered writes take the case's block schema from.
    const reads =
      parser === undefined || staged.dispatch.some((read) => read.path === BLOCK_SCHEMA_ROUTE)
        ? staged.dispatch
        : [...staged.dispatch, blockSchemaRead(parser.embeddedSchema())];
    const dispatch = origin(
      await dispatchReplayStandIn(directory, {
        reads,
        withheld: staged.withheld,
        at: staged.at,
        session,
        ...(parser === undefined
          ? {}
          : { writes: new ReplayWrites(reads, { at: staged.at, filed, spareKeys }, parser) }),
        onFault: (fault) => {
          faults.push(fault);
          stop.abort();
        },
      })
    );
    const envoy = origin(await recordingStandIn(directory, "envoy"));
    const daemon = origin(await recordingStandIn(directory, "daemon"));
    // Use the rig's GitHub CLI stand-in: it records argv, stdin and body files even when a
    // route is absent, and it never calls gh. Keep its fixture and call log out of the checkout.
    const gh = path.join(import.meta.dir, "gh-standin.ts");
    await writeFile(
      path.join(directory, "fixtures.json"),
      JSON.stringify({
        routes: staged.world.github,
        current: staged.world.moment === "planning" ? undefined : staged.world.pull.number,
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
    const launched = launch(
      cwd,
      {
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
      },
      stop.signal
    );
    // A session the stop ended fails as it may; the stand-in's fault is the run's error.
    await launched.catch((error: unknown) => {
      if (faults.length === 0) throw error;
    });
    const [fault] = faults;
    if (fault !== undefined) {
      throw new Error(
        `the replay's Dispatch stand-in failed on ${fault.method} ${fault.path} and answered it nothing, so the owner's session was stopped: ${fault.fault}`
      );
    }
    return built;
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
    await runStagedCase(input, directory, process.env, (cwd, env, signal) =>
      checked(command, { cwd, env, signal })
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
    blockSchema: (commit, repository) =>
      caseGit(repository, ["show", `${commit}:${BLOCK_SCHEMA_FILE}`]),
    dispatch: captureDispatch,
    transcript: (sessionPath) => sessionStoreRead(sessionPath, sessionEnv),
    scan: (file) => {
      // The unpinned guard can answer clean when no shared check is installed.
      required(process.env, "LEGION_LEAK_CHECKER_MANIFEST_SHA256");
      return scanWithLeakGuard(file);
    },
    // The credentials form of the legion `SKILL_REBUILD_LEGION` names, one built from this
    // checkout in a pod whose own legion has none.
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
