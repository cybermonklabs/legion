import { join } from "node:path";
import { pathToFileURL } from "node:url";
import { isDeepStrictEqual } from "node:util";
import { dispatchAskTarget } from "../../skills/owner-proxy/scripts/lib/dispatch-ask.ts";
import { asObject } from "../../skills/owner-proxy/scripts/lib/json.ts";
import {
  firstSpecReviewAfter,
  specVersionRef,
} from "../../skills/owner-proxy/scripts/lib/spec-round-versions.ts";
import { compareReplayTimes, replayNanoseconds } from "./replay-time";
import type { SpecEditReceipt, SpecVersionSet } from "./spec-round";

type Read = (path: string) => Promise<unknown>;

interface ReplaySpecPin {
  ref: string;
  artifact: string;
  nativeVersion: number;
  version: number;
  approvedAt: string;
}

export interface FrozenSpecReads {
  at: string;
  specs: Record<string, string[]>;
  learningTo?: string;
  reads: ReadonlyMap<string, unknown>;
  documents?: readonly ReplaySpecPin[];
}

interface ApprovedSpec {
  ref: string;
  artifact: string;
  version: number;
  nativeVersion?: number;
  markdown?: string;
  approvedAt: string;
  learnedSources: SpecEditReceipt[];
}

type SelectSpecGuidance = (
  config: { owner: { email: string }; specs: Record<string, string[]>; learning_to?: string },
  project: string,
  options: {
    guidanceAt: string;
    read: Read;
    proofRead?: Read;
    replayPins?: readonly ReplaySpecPin[];
  }
) => Promise<{ documents: ApprovedSpec[] }>;

interface Snapshot {
  at: string;
  versions: SpecVersionSet;
  reads?: Record<string, unknown>;
}

export type SpecSnapshotEvidence = Pick<Snapshot, "at" | "versions">;

function stringLists(raw: unknown, problem: string): Record<string, string[]> {
  const value = asObject(raw);
  if (!value || !Object.keys(value).length) throw new Error(problem);
  const lists = Object.entries(value).map(([project, refs]) => {
    if (
      !/^[A-Z][A-Z0-9]{1,9}$/.test(project) ||
      !Array.isArray(refs) ||
      refs.some((ref) => typeof ref !== "string" || !ref.startsWith("dispatch://")) ||
      new Set(refs).size !== refs.length
    ) {
      throw new Error(problem);
    }
    return [project, refs as string[]] as const;
  });
  return Object.fromEntries(lists);
}

function snapshot(value: unknown): Snapshot {
  const raw = asObject(value);
  if (!raw || typeof raw.at !== "string" || replayNanoseconds(raw.at) === null) {
    throw new Error("Each Spec set needs a fixed native read time");
  }
  const reads = asObject(raw.reads) ?? undefined;
  if (raw.reads !== undefined && !reads) throw new Error("The Spec read tape must be an object");
  return {
    at: raw.at,
    reads,
    versions: stringLists(raw.versions, "Expected each pinned Spec version set"),
  };
}

export async function freezeSpecComparison(
  raw: unknown,
  checkout: string,
  owner: string,
  readNative?: Read
) {
  const input = asObject(raw);
  if (!input || typeof input.editedAt !== "string" || typeof input.reviewAt !== "string") {
    throw new Error("The Spec comparison needs editedAt and the configured reviewAt");
  }
  if (replayNanoseconds(input.editedAt) === null) throw new Error("Invalid approved edit time");
  const scheduledAt = firstSpecReviewAfter(input.editedAt, input.reviewAt);
  const before = snapshot(input.previous);
  const after = snapshot(input.current);
  if (
    compareReplayTimes(before.at, input.editedAt) >= 0 ||
    compareReplayTimes(after.at, input.editedAt) < 0 ||
    compareReplayTimes(after.at, scheduledAt) !== 0 ||
    isDeepStrictEqual(before.versions, after.versions)
  ) {
    throw new Error(
      "The Spec sets must differ and bracket the approved edit by its first review_at"
    );
  }
  const previous = await freezeSnapshot(input, before, checkout, owner, readNative);
  const current = await freezeSnapshot(input, after, checkout, owner, readNative);
  const changedProjects = Object.keys(after.versions).filter(
    (project) => !isDeepStrictEqual(before.versions[project], after.versions[project])
  );
  const changes = changedProjects.flatMap((project) =>
    (current.documentsByProject.get(project) ?? []).filter(
      (document) => !before.versions[project]?.includes(specVersionRef(document))
    )
  );
  const changedAt = changes.map(({ approvedAt }) => approvedAt).sort(compareReplayTimes)[0];
  if (
    !changedAt ||
    compareReplayTimes(changedAt, input.editedAt) !== 0 ||
    changes.some(
      ({ approvedAt }) =>
        !(
          compareReplayTimes(before.at, approvedAt) < 0 &&
          compareReplayTimes(approvedAt, after.at) <= 0
        )
    )
  ) {
    throw new Error(
      "The Spec schedule must use the first verified approval after the previous set"
    );
  }
  return {
    previous,
    current,
    before: before.versions,
    after: after.versions,
    beforeAt: before.at,
    afterAt: after.at,
    scheduledAt,
    changedProjects,
  };
}

export async function freezeSpecSnapshot(
  raw: unknown,
  checkout: string,
  owner: string,
  readNative?: Read
) {
  const input = asObject(raw);
  if (!input) throw new Error("Expected a fixed Spec snapshot");
  const pin = snapshot(input);
  const { byProject } = await freezeSnapshot(input, pin, checkout, owner, readNative);
  return { byProject, evidence: { at: pin.at, versions: pin.versions } };
}

async function freezeSnapshot(
  input: Record<string, unknown>,
  pin: Snapshot,
  checkout: string,
  owner: string,
  readNative?: Read
) {
  const specs = stringLists(input.specs, "Expected the configured Spec documents by project");
  const learningTo = typeof input.learningTo === "string" ? input.learningTo : undefined;
  const module = await import(
    pathToFileURL(join(checkout, "skills/owner-proxy/scripts/lib/judge-spec-guidance.ts")).href
  );
  const select: SelectSpecGuidance | undefined = module.readJudgeSpecGuidance;
  if (typeof select !== "function")
    throw new Error("The pinned judge has no approved Spec selector");
  const selectGuidance = select;
  const config = { owner: { email: owner }, specs, learning_to: learningTo };

  const selected: SpecVersionSet = {};
  const byProject = new Map<string, FrozenSpecReads>();
  const documentsByProject = new Map<string, ApprovedSpec[]>();
  const learned: SpecEditReceipt[] = [];
  const privateReads = new Map<string, unknown>();
  async function read(path: string) {
    if (privateReads.has(path)) return privateReads.get(path);
    const value = pin.reads
      ? Object.hasOwn(pin.reads, path)
        ? pin.reads[path]
        : undefined
      : await readNative?.(path);
    if (value === undefined) throw new Error(`The Spec snapshot lacks ${path}`);
    privateReads.set(path, value);
    return value;
  }
  for (const project of Object.keys(specs)) {
    const { documents } = await selectGuidance(config, project, {
      guidanceAt: pin.at,
      read,
      proofRead: read,
    });
    const replayPins = documents.map(({ ref, artifact, version, nativeVersion, approvedAt }) => ({
      ref,
      artifact,
      nativeVersion: nativeVersion ?? version,
      version,
      approvedAt,
    }));
    const reads = new Map<string, unknown>();
    const replay = await selectGuidance(config, project, {
      replayPins,
      guidanceAt: pin.at,
      async read(path) {
        if (!reads.has(path)) reads.set(path, await read(path));
        return reads.get(path);
      },
    });
    const material = ({ ref, artifact, version, markdown }: ApprovedSpec) => ({
      ref,
      artifact,
      version,
      markdown,
    });
    if (!isDeepStrictEqual(replay.documents.map(material), documents.map(material)))
      throw new Error(`The pinned Spec replay selects different guidance for ${project}`);
    byProject.set(project, { at: pin.at, specs, learningTo, reads, documents: replayPins });
    documentsByProject.set(project, documents);
    selected[project] = documents.map(specVersionRef);
    learned.push(...documents.flatMap(({ learnedSources }) => learnedSources));
  }
  if (!isDeepStrictEqual(pin.versions, selected)) {
    throw new Error(`The approved Spec versions read at ${pin.at} differ from their pins`);
  }
  return { byProject, documentsByProject, learned, read };
}

export async function bindLearnedAnswers(
  learned: readonly SpecEditReceipt[],
  answerRefs: readonly string[],
  owner: string,
  cut: string,
  read: Read
) {
  return Promise.all(
    learned.map(async (receipt) => {
      const base = receipt.source.split("#", 1)[0];
      if (!/\/ask\/[^/]+$/.test(base) || !answerRefs.some((ref) => ref.split("#", 1)[0] === base))
        return receipt;
      if (base !== receipt.source && !answerRefs.includes(base)) return receipt;
      const source = dispatchAskTarget(base);
      const edit = dispatchAskTarget(receipt.ask);
      const learning = asObject(
        await read(`/api/v2/asks/${edit.id}?as_of=${encodeURIComponent(cut)}`)
      );
      const opened = learning?.created_at;
      if (
        learning?.ref !== receipt.ask ||
        typeof opened !== "string" ||
        !(compareReplayTimes(opened, cut) <= 0)
      )
        throw new Error(`Cannot date the learning ask ${receipt.ask} for ${receipt.source}`);
      const original = asObject(
        await read(`/api/v2/asks/${source.id}?include=thread&as_of=${encodeURIComponent(opened)}`)
      );
      const history = asObject(original?.thread)?.answers;
      if (original?.ref !== base || !Array.isArray(history))
        throw new Error(`No dated answer history for learning source ${receipt.source}`);
      const times = new Set<string>();
      for (const raw of history) {
        const answer = asObject(raw);
        if (
          !answer ||
          typeof answer.user !== "string" ||
          typeof answer.at !== "string" ||
          !(compareReplayTimes(answer.at, opened) <= 0)
        )
          throw new Error(`Unreadable dated answer history for learning source ${receipt.source}`);
        if (answer.act == null && answer.user.toLowerCase() === owner.toLowerCase())
          times.add(answer.at);
      }
      if (times.size !== 1)
        throw new Error(`The learning source ${receipt.source} needs one exact owner's answer`);
      return { ...receipt, answerAt: [...times][0] };
    })
  );
}
