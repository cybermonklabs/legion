import { asObject } from "./json.ts";
import { UnreadableDispatchFact } from "./judge-read-failures.ts";
import {
  type DailyReadConfig,
  getDailyFact,
  readDailyFact,
} from "./learning-daily-history-read.ts";
import type { OwnerWords } from "./learning-daily-sources.ts";
import { verifiedOwnerActor } from "./learning-daily-store-identity.ts";
import { type DailyRunInput, withinDailyCut } from "./learning-run-input.ts";

interface SpecIdentity {
  project: string;
  artifact: string;
  document: string;
  slug: string;
  version: number | null;
}

interface SpecSnapshot {
  markdown: string;
  paragraphs: ReadonlyMap<string, string>;
  blocks?: ReadonlyMap<string, string>;
  version: number | null;
}

interface ImmutableSpecVersion {
  number: number;
  created_at: string;
  markdown: string;
  authors: unknown;
}

export interface SpecReaders {
  config?: DailyReadConfig;
  readSnapshot: (
    artifact: string,
    version: number,
    immutable: ImmutableSpecVersion,
    project: string
  ) => Promise<SpecSnapshot>;
  readVersion?: (path: string) => Promise<unknown>;
}

type RunBounds = Pick<DailyRunInput, "sourceStart" | "from" | "to" | "after"> & { head: number };
type NativeEvent = Record<string, unknown> & { id: number; created_at: string };

interface SpecBlockChange {
  block: string;
  before: string | null;
  after: string | null;
}

export interface OwnerSpecEdit {
  artifact: string;
  beforeVersion: number;
  afterVersion: number;
  blocks: SpecBlockChange[];
}

export interface OwnerSpecWords extends OwnerWords {
  specEdit: OwnerSpecEdit;
}

function soleDirectAuthor(authors: unknown, owner: string): boolean {
  return Array.isArray(authors) && authors.length === 1 && verifiedOwnerActor(authors[0], owner);
}

function inRun(event: NativeEvent, bounds: RunBounds) {
  const at = Date.parse(event.created_at);
  const from = bounds.after === undefined ? bounds.from : bounds.sourceStart;
  return (
    event.id > (bounds.after ?? 0) &&
    event.id <= bounds.head &&
    at >= +from &&
    withinDailyCut(event.created_at, bounds.to)
  );
}

async function immutableSpecVersion(
  spec: SpecIdentity,
  number: number,
  readVersion: NonNullable<SpecReaders["readVersion"]>,
  config: DailyReadConfig | undefined,
  expected?: { createdAt: unknown; owner: string }
): Promise<ImmutableSpecVersion> {
  const path = `/api/v1/artifacts/${spec.artifact}/versions/${number}`;
  const read = async () => {
    const version = asObject(await readVersion(path));
    if (
      version?.number !== number ||
      typeof version.markdown !== "string" ||
      typeof version.created_at !== "string" ||
      !Number.isFinite(Date.parse(version.created_at))
    ) {
      throw new UnreadableDispatchFact(
        `Dispatch did not return immutable version ${number} of the Spec`
      );
    }
    if (
      expected &&
      (version.created_at !== expected.createdAt ||
        !soleDirectAuthor(version.authors, expected.owner))
    ) {
      throw new UnreadableDispatchFact(
        `Immutable Spec version ${number} disagrees with its owner event`
      );
    }
    return {
      number,
      created_at: version.created_at,
      markdown: version.markdown,
      authors: version.authors,
    };
  };
  return config ? readDailyFact(config, ownerEditRead(spec, number), path, read) : read();
}

function ownerEditRead(spec: SpecIdentity, revision: number) {
  return {
    kind: "proxy" as const,
    item: `dispatch://${spec.project}/artifact/${spec.artifact}`,
    project: spec.project,
    revision,
    arrived: null,
  };
}

async function unreadableOwnerEdit(
  config: DailyReadConfig | undefined,
  spec: SpecIdentity,
  revision: number,
  read: string,
  message: string
): Promise<never> {
  const fail = async () => {
    throw new UnreadableDispatchFact(message);
  };
  return config ? readDailyFact(config, ownerEditRead(spec, revision), read, fail) : fail();
}

async function exactBlocks(
  spec: SpecIdentity,
  immutable: ImmutableSpecVersion,
  readSnapshot: SpecReaders["readSnapshot"],
  config: DailyReadConfig | undefined
) {
  const snapshot = await readSnapshot(spec.artifact, immutable.number, immutable, spec.project);
  if (
    snapshot.version !== immutable.number ||
    snapshot.markdown.trimEnd() !== immutable.markdown.trimEnd()
  ) {
    await unreadableOwnerEdit(
      config,
      spec,
      immutable.number,
      `/api/v1/artifacts/${spec.artifact}/versions/${immutable.number} historical blocks`,
      `Dispatch did not return the exact blocks of Spec version ${immutable.number}`
    );
  }
  return snapshot.blocks ?? snapshot.paragraphs;
}

export async function collectDirectSpecEdits(
  events: readonly NativeEvent[],
  specs: readonly SpecIdentity[],
  owner: string,
  bounds: RunBounds,
  unavailable: (project: string, ref: string, error: unknown, artifact: string) => void,
  { config, readSnapshot, readVersion = getDailyFact }: SpecReaders
) {
  const byArtifact = new Map(specs.map((spec) => [spec.artifact, spec]));
  const words: OwnerSpecWords[] = [];
  const protectedBlocks = new Map<string, Set<string>>();
  const ownerId = owner.toLowerCase();
  for (const event of events) {
    if (
      event.type !== "artifact.version" ||
      event.issue_key != null ||
      !inRun(event, bounds) ||
      !verifiedOwnerActor(event.actor, ownerId) ||
      typeof event.artifact_id !== "string"
    )
      continue;
    const spec = byArtifact.get(event.artifact_id);
    if (!spec || spec.project !== event.project) continue;
    const root = `dispatch://${spec.project}/artifact/${spec.slug}`;
    const payload = asObject(event.payload);
    const version = asObject(payload?.version);
    const number = version?.number;
    if (
      payload?.artifact_id !== spec.artifact ||
      typeof number !== "number" ||
      !Number.isSafeInteger(number) ||
      number < 1
    ) {
      try {
        await unreadableOwnerEdit(
          config,
          spec,
          event.id,
          `Dispatch event ${event.id}`,
          "Dispatch did not identify the owner's Spec version"
        );
      } catch (error) {
        unavailable(spec.project, root, error, spec.artifact);
      }
      continue;
    }
    if (number === 1 || !soleDirectAuthor(version?.authors, ownerId)) continue;
    try {
      if (spec.version === null || number > spec.version) {
        await unreadableOwnerEdit(
          config,
          spec,
          number,
          "current Spec text",
          `The current Spec snapshot does not include owner version ${number}`
        );
      }
      const after = await immutableSpecVersion(spec, number, readVersion, config, {
        createdAt: version?.created_at,
        owner: ownerId,
      });
      const before = await immutableSpecVersion(spec, number - 1, readVersion, config);
      if (before.markdown.trimEnd() === after.markdown.trimEnd()) continue;
      const [prior, edited] = await Promise.all([
        exactBlocks(spec, before, readSnapshot, config),
        exactBlocks(spec, after, readSnapshot, config),
      ]);
      if (prior.size === 0 && edited.size === 0) {
        await unreadableOwnerEdit(
          config,
          spec,
          number,
          "addressable historical Spec blocks",
          `Dispatch did not return any addressable blocks for changed Spec version ${number}`
        );
      }
      const blocks: SpecBlockChange[] = [];
      for (const block of new Set([...prior.keys(), ...edited.keys()])) {
        const beforeText = prior.get(block) ?? null;
        const afterText = edited.get(block) ?? null;
        if (beforeText !== afterText) blocks.push({ block, before: beforeText, after: afterText });
      }
      if (blocks.length === 0) continue;
      const protectedInSpec = protectedBlocks.get(spec.artifact) ?? new Set<string>();
      for (const { block } of blocks) protectedInSpec.add(block);
      protectedBlocks.set(spec.artifact, protectedInSpec);
      const fragment =
        blocks.length === 1 && blocks[0].after !== null
          ? `#b-${encodeURIComponent(blocks[0].block)}`
          : "";
      words.push({
        project: spec.project,
        text: blocks.flatMap(({ after }) => (after === null ? [] : [after])).join("\n\n"),
        context: spec.document,
        link: `${root}${fragment}@v${number}`,
        at: event.created_at,
        eventId: event.id,
        specEdit: {
          artifact: spec.artifact,
          beforeVersion: number - 1,
          afterVersion: number,
          blocks,
        },
      });
    } catch (error) {
      unavailable(spec.project, `${root}@v${number}`, error, spec.artifact);
    }
  }
  return { words, protectedBlocks };
}
