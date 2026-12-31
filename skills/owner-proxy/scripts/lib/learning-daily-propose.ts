import { dispatchCreateKey } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import { asObject } from "./json.ts";
import { UnreadableJudgeFact } from "./judge-read-failures.ts";
import { dailyCitedContext } from "./learning-daily-context.ts";
import { type DailyEdit, type ProjectSpec, projectSpec } from "./learning-daily-documents.ts";
import { type DailySpecDocument, findAndCheckDailyEdits } from "./learning-daily-find-check.ts";
import {
  type DailyReadFailure,
  getDailyFact,
  readDailyFact,
  readDailySpecText,
} from "./learning-daily-history-read.ts";
import type { OwnerWords } from "./learning-daily-sources.ts";
import { collectDirectSpecEdits, type SpecReaders } from "./learning-run-input-owner-edits.ts";

export async function proposeEdits(
  config: ProxyConfig,
  sources: OwnerWords[],
  input: {
    events: Parameters<typeof collectDirectSpecEdits>[0];
    bounds: Parameters<typeof collectDirectSpecEdits>[3];
    seen: ReadonlySet<string>;
  },
  excludedAsks: ReadonlySet<string>,
  historyUnavailable: (project: string, ref: string, error: unknown, artifact: string) => void,
  unavailable: (project: string, ref: string, error: unknown) => void,
  unreadProjects: ReadonlySet<string>,
  unreadArtifacts: ReadonlySet<string>,
  readSnapshot: SpecReaders["readSnapshot"],
  sourceUnavailable: (ref: string, error: DailyReadFailure) => void,
  possiblyOwnAsk: (ref: string) => boolean | Promise<boolean>
) {
  const start = input.bounds.from.toISOString();
  const owner = config.owner.email.toLowerCase();
  const docs: (DailySpecDocument & ProjectSpec)[] = [];
  const unlistedProjects = new Set<string>();
  const projects = new Set([
    ...Object.keys(config.projects),
    ...sources.map(({ project }) => project),
  ]);
  for (const project of projects) {
    if (unreadProjects.has("") || unreadProjects.has(project)) continue;
    try {
      const path = `/api/v1/projects/${project}/artifacts?unlinked=true`;
      const items = await readDailyFact(
        config,
        {
          kind: "proxy",
          item: `dispatch://${project}`,
          project,
          revision: "current",
          arrived: null,
        },
        path,
        async () => {
          const items = await getDailyFact(path);
          if (!Array.isArray(items))
            throw new UnreadableJudgeFact("Dispatch did not return the project documents");
          return items;
        }
      );
      for (const item of items) {
        const spec = projectSpec(item, project);
        if (!spec) continue;
        try {
          const current = await readDailySpecText(config, spec);
          const created = asObject(item)?.created_at;
          const baseline =
            typeof created === "string" && Date.parse(created) > Date.parse(start)
              ? { markdown: "", version: null, paragraphs: new Map<string, string>() }
              : await readDailySpecText(config, spec, start);
          docs.push({ ...spec, ...current, start: baseline });
        } catch (error) {
          historyUnavailable(
            project,
            `dispatch://${project}/artifact/${spec.artifact}`,
            error,
            spec.artifact
          );
        }
      }
    } catch (error) {
      unlistedProjects.add(project);
      unavailable(project, `dispatch://${project}`, error);
    }
  }
  const { words: direct, protectedBlocks } = await collectDirectSpecEdits(
    input.events,
    docs,
    owner,
    input.bounds,
    historyUnavailable,
    { config, readSnapshot }
  );
  const newDirect = direct.filter(({ eventId }) => !input.seen.has(`event:${eventId}`));
  const readyDocs = docs.filter(
    ({ project, artifact }) => !unreadProjects.has(project) && !unreadArtifacts.has(artifact)
  );
  const readySources = [...sources, ...newDirect]
    .filter(({ project }) => !unreadProjects.has(project) && !unlistedProjects.has(project))
    .sort((left, right) => Date.parse(left.at ?? start) - Date.parse(right.at ?? start));
  const retrySources: OwnerWords[] = [];
  const proposed = await findAndCheckDailyEdits(
    config.model,
    readySources,
    readyDocs,
    dailyCitedContext(config, start, excludedAsks, possiblyOwnAsk),
    (error) => {
      throw error;
    },
    protectedBlocks,
    (source, error) => {
      sourceUnavailable(source.link, error);
      if (!error.terminal) retrySources.push(source);
    }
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
  return { proposals, direct: newDirect, protectedBlocks, retrySources };
}
