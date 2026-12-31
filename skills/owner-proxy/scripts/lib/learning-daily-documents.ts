import { dispatchCreateKey } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import { asObject } from "./json.ts";
import { dailyCitedContext } from "./learning-daily-context.ts";
import { getLearning } from "./learning-daily-events.ts";
import { type DailySpecDocument, findAndCheckDailyEdits } from "./learning-daily-find-check.ts";
import { blockId } from "./learning-daily-find-check-input.ts";
import type { OwnerWords } from "./learning-daily-sources.ts";
import { uuid } from "./learning-daily-store-identity.ts";
import { collectDirectSpecEdits } from "./learning-run-input-owner-edits.ts";

interface ProjectSpec {
  project: string;
  artifact: string;
  document: string;
  slug: string;
}

interface SpecSnapshot {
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
}

export { plainLine } from "./learning-daily-find-check-input.ts";

export function readSpecText(artifact: string): Promise<SpecText>;
export function readSpecText(
  artifact: string,
  historicalAt: string | number
): Promise<SpecSnapshot>;
export async function readSpecText(
  artifact: string,
  historicalAt?: string | number
): Promise<SpecSnapshot> {
  const numbered = typeof historicalAt === "number";
  const historical = historicalAt !== undefined;
  const root = `/api/v1/artifacts/${artifact}`;
  const path = numbered
    ? `${root}/versions/${historicalAt}?blocks=true`
    : `${root}/text?blocks=true${historicalAt ? `&as_of=${encodeURIComponent(historicalAt)}` : ""}`;
  const value = asObject(await getLearning(path)) ?? {};
  const { markdown, blocks, token, delete_count, unsettled } = value;
  const version = numbered ? value.number : value.version;
  if (
    unsettled === true ||
    typeof markdown !== "string" ||
    !Array.isArray(blocks) ||
    (numbered && version !== historicalAt) ||
    (version !== null &&
      (typeof version !== "number" || !Number.isSafeInteger(version) || version < 1))
  ) {
    throw new Error(`${path} did not return settled document text, revision and blocks`);
  }
  const bytes = Buffer.from(markdown);
  const paragraphs = new Map<string, string>();
  const addressable = new Map<string, string>();
  for (const value of blocks) {
    const { id, type, from, to, token: blockToken } = asObject(value) ?? {};
    if (historical && !id) continue;
    const valid =
      typeof id === "string" &&
      blockId.test(id) &&
      !addressable.has(id) &&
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
      throw new Error(`${path} returned an invalid paragraph range or ID`);
    if (!valid) continue;
    const wording = bytes.subarray(from, to).toString().trim();
    addressable.set(id, wording);
    if (type === "paragraph") paragraphs.set(id, wording);
  }
  const snapshot = { markdown, paragraphs, version, blocks: addressable };
  if (historical) return snapshot;
  if (
    typeof token !== "string" ||
    !token ||
    typeof delete_count !== "number" ||
    !Number.isSafeInteger(delete_count) ||
    delete_count < 0
  ) {
    throw new Error(`${path} did not return a write precondition`);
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

export async function proposeEdits(
  config: ProxyConfig,
  sources: OwnerWords[],
  input: {
    events: Parameters<typeof collectDirectSpecEdits>[0];
    bounds: Parameters<typeof collectDirectSpecEdits>[3];
    seen: ReadonlySet<string>;
  },
  excludedAsks: ReadonlySet<string>,
  failed: (ref: string, error: unknown) => void,
  unavailable: (project: string, ref: string, error: unknown) => void,
  unreadProjects: ReadonlySet<string>
) {
  const start = input.bounds.from.toISOString();
  const owner = config.owner.email.toLowerCase();
  const docs: (DailySpecDocument & ProjectSpec)[] = [];
  const projects = new Set([
    ...Object.keys(config.projects),
    ...sources.map(({ project }) => project),
  ]);
  for (const project of projects) {
    try {
      const items = await getLearning(`/api/v1/projects/${project}/artifacts?unlinked=true`);
      if (!Array.isArray(items)) throw new Error("Dispatch did not return the project documents");
      for (const item of items) {
        const spec = projectSpec(item, project);
        if (!spec) continue;
        try {
          const current = await readSpecText(spec.artifact);
          const created = asObject(item)?.created_at;
          const baseline =
            typeof created === "string" && Date.parse(created) > Date.parse(start)
              ? { markdown: "", version: null, paragraphs: new Map<string, string>() }
              : await readSpecText(spec.artifact, start);
          docs.push({ ...spec, ...current, start: baseline });
        } catch (error) {
          unavailable(project, `dispatch://${project}/artifact/${spec.artifact}`, error);
        }
      }
    } catch (error) {
      unavailable(project, `dispatch://${project}`, error);
    }
  }
  const { words: direct, protectedBlocks } = await collectDirectSpecEdits(
    input.events,
    docs,
    owner,
    input.bounds,
    unavailable,
    { readSnapshot: readSpecText }
  );
  const newDirect = direct.filter(({ eventId }) => !input.seen.has(`event:${eventId}`));
  const readyDocs = docs.filter(({ project }) => !unreadProjects.has(project));
  const readySources = [...sources, ...newDirect]
    .filter(({ project }) => !unreadProjects.has(project))
    .sort((left, right) => Date.parse(left.at ?? start) - Date.parse(right.at ?? start));
  const proposed = await findAndCheckDailyEdits(
    config.model,
    readySources,
    readyDocs,
    dailyCitedContext(owner, start, excludedAsks),
    (error) => failed("dispatch://owner-proxy/daily-learning", error),
    protectedBlocks
  );
  const proposals: DailyEdit[] = proposed.flatMap(({ artifact, block, source, text }) => {
    const doc = readyDocs.find((doc) => doc.artifact === artifact);
    const words = readySources.find((row) => row.link === source);
    const old = block === null ? null : doc?.paragraphs.get(block);
    if (!doc || !words || old === undefined) return [];
    return [
      {
        artifact,
        block,
        baseVersion: doc.version ?? undefined,
        old,
        text,
        source,
        project: doc.project,
        document: doc.document,
        slug: doc.slug,
        words: dispatchCreateKey(
          "learning-words",
          words.text.trim().replace(/\s+/g, " "),
          JSON.stringify(words.selected ?? [])
        ),
      },
    ];
  });
  return { proposals, direct: newDirect, protectedBlocks };
}
