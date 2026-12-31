import { asObject } from "./json.ts";
import { getLearning } from "./learning-daily-events.ts";
import { blockId } from "./learning-daily-find-check-input.ts";
import { uuid } from "./learning-daily-store-identity.ts";
import { readVisibleVersionBlocks, VersionTextMismatch } from "./learning-version-text.ts";

export interface ProjectSpec {
  project: string;
  artifact: string;
  document: string;
  slug: string;
}

export interface SpecSnapshot {
  markdown: string;
  paragraphs: Map<string, string>;
  blocks?: ReadonlyMap<string, string>;
  version: number | null;
}

export interface SpecText extends SpecSnapshot {
  token: string;
  deleteCount: number;
}

const specName = /^spec-[\w-]+\.md$/i;

export interface DailyEdit {
  project: string;
  artifact: string;
  document: string;
  slug: string;
  block: string | null;
  baseVersion?: number;
  old: string | null;
  text: string;
  source: string;
  words: string;
  supersedes?: string;
  keep?: { key: string; version: number; block: string };
  revert?: string;
}

export { plainLine } from "./learning-daily-find-check-input.ts";

export function readSpecText(artifact: string): Promise<SpecText>;
export function readSpecText(
  artifact: string,
  historicalAt: string | number | undefined,
  immutable?: unknown,
  read?: (path: string) => Promise<unknown>
): Promise<SpecSnapshot>;
export async function readSpecText(
  artifact: string,
  historicalAt?: string | number,
  immutable?: unknown,
  read = getLearning
): Promise<SpecSnapshot> {
  const historical = historicalAt !== undefined;
  const path = `/api/v1/artifacts/${artifact}/text?blocks=true`;
  const value =
    typeof historicalAt === "number"
      ? (await readVisibleVersionBlocks(read, artifact, historicalAt, immutable)).text
      : (asObject(
          await read(historicalAt ? `${path}&as_of=${encodeURIComponent(historicalAt)}` : path)
        ) ?? {});
  const { markdown, blocks, token, delete_count, unsettled, version } = value;
  if (unsettled === true)
    throw new Error(`${path} did not return settled document text, revision and blocks`);
  if (
    typeof markdown !== "string" ||
    !Array.isArray(blocks) ||
    (version !== null &&
      (typeof version !== "number" || !Number.isSafeInteger(version) || version < 1))
  ) {
    throw new VersionTextMismatch(`${path} did not return document text, revision and blocks`);
  }
  const bytes = Buffer.from(markdown);
  const paragraphs = new Map<string, string>();
  const byId = new Map<string, string>();
  for (const value of blocks) {
    const { id, type, from, to, token: blockToken } = asObject(value) ?? {};
    if (historical && !id) continue;
    const valid =
      typeof id === "string" &&
      blockId.test(id) &&
      !byId.has(id) &&
      typeof from === "number" &&
      Number.isSafeInteger(from) &&
      from >= 0 &&
      typeof to === "number" &&
      Number.isSafeInteger(to) &&
      to > from &&
      to <= bytes.length;
    if (
      type === "paragraph" &&
      (!valid || (!historical && (typeof blockToken !== "string" || !blockToken)))
    )
      throw new VersionTextMismatch(`${path} returned an invalid paragraph range or ID`);
    if (!valid) continue;
    const wording = bytes.subarray(from, to).toString().trim();
    byId.set(id, wording);
    if (type === "paragraph") paragraphs.set(id, wording);
  }
  const snapshot = { markdown, paragraphs, version, blocks: byId };
  if (historical) return snapshot;
  if (
    typeof token !== "string" ||
    !token ||
    typeof delete_count !== "number" ||
    !Number.isSafeInteger(delete_count) ||
    delete_count < 0
  ) {
    throw new VersionTextMismatch(`${path} did not return a write precondition`);
  }
  const current: SpecText = { ...snapshot, token, deleteCount: delete_count };
  return current;
}

export function projectSpec(value: unknown, project: string): ProjectSpec | undefined {
  const {
    id,
    kind,
    name,
    slug,
    issue_key,
    project: owner,
    retired,
    session_id,
  } = asObject(value) ?? {};
  if (
    kind !== "doc" ||
    issue_key !== null ||
    owner !== project ||
    retired === true ||
    session_id ||
    typeof id !== "string" ||
    !uuid.test(id) ||
    typeof name !== "string" ||
    !specName.test(name) ||
    typeof slug !== "string" ||
    !/^[\w.-]+$/.test(slug)
  )
    return;
  return { project, artifact: id, document: name, slug };
}
