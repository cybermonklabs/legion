import { isDeepStrictEqual } from "node:util";
import type { WorkItem } from "../kinds/registry.ts";
import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import {
  compareSpecTimes,
  firstSpecReviewAfter,
  latestHistoricalRound,
  measuredSpecSet,
  type SpecVersion,
  specVersionRef,
} from "./spec-round-versions.ts";
import { registerWakeHooks } from "./wake-hooks.ts";

interface ApprovedSpec extends SpecVersion {
  approvedAt: string;
}

interface ProjectSpecs {
  project: string;
  documents: readonly ApprovedSpec[];
}

type ReadSpec = (
  config: ProxyConfig,
  project: string,
  options: { guidanceAt: string }
) => Promise<{ documents: readonly ApprovedSpec[] }>;

const kinds = ["approvals", "questions"];

export function registerSpecRoundWork(read: ReadSpec): void {
  const work = new WeakMap<ProxyConfig, WorkItem>();
  registerWakeHooks({
    async onPeriodicWake({ config, ledger, now }) {
      work.delete(config);
      const specs = asObject(asObject(config)?.specs);
      if (!specs || !Object.keys(specs).length) return;
      try {
        const records = await ledger.readDays();
        const next = await nextSpecRoundWork(config, records, now, Object.keys(specs), read);
        if (next) work.set(config, next);
      } catch (error) {
        console.error(`Could not determine the next Spec comparison: ${String(error)}`);
      }
    },
    scheduledWork({ config, records }) {
      const next = work.get(config);
      if (!next) return [];
      const revision = asObject(next.revision);
      const finished = kinds.every((kind) =>
        records.some(
          (row) =>
            row.kind === kind &&
            row.type === "round" &&
            row.measurement === "historical" &&
            row.project === undefined &&
            row.scheduled_at === revision?.scheduledAt &&
            isDeepStrictEqual(asObject(row.spec_versions)?.current, revision?.current)
        )
      );
      return finished ? [] : [next];
    },
  });
}

export async function nextSpecRoundWork(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  now: Date,
  projects: readonly string[],
  read: ReadSpec
): Promise<WorkItem | undefined> {
  const rounds = records.filter(
    (row) =>
      row.type === "round" &&
      kinds.includes(row.kind) &&
      row.measurement === "historical" &&
      row.project === undefined &&
      measuredSpecSet(row) !== undefined
  );
  const latest = kinds.map((kind) =>
    rounds.reduce<ProxyEntry | undefined>(
      (previous, row) => (row.kind === kind ? latestHistoricalRound(previous, row) : previous),
      undefined
    )
  );
  const prior = latest
    .flatMap((row) => {
      const measured = row && measuredSpecSet(row);
      return row && measured ? [{ row, ...measured }] : [];
    })
    .sort((a, b) => compareSpecTimes(a.at, b.at))[0];
  if (!prior) return;
  async function select(at: string) {
    return Promise.all(
      projects.map(async (project) => ({
        project,
        ...(await read(config, project, { guidanceAt: at })),
      }))
    );
  }
  const versionSet = (selected: readonly ProjectSpecs[]) =>
    Object.fromEntries(
      selected.map(({ project, documents }) => [project, documents.map(specVersionRef)])
    );
  const previousAt = prior.at;
  const day = 86_400_000;
  const firstSlot = Date.parse(firstSpecReviewAfter(previousAt, config.review_at));
  let low = 0;
  let high = Math.floor((now.getTime() - firstSlot) / day);
  if (high < 0) return;
  const slot = (index: number) => new Date(firstSlot + index * day).toISOString();
  const previous = versionSet(await select(previousAt));
  if (!isDeepStrictEqual(prior.versions, previous)) {
    throw new Error("The previous Spec approval set differs from the last round receipt");
  }
  let observed = await select(slot(high));
  if (isDeepStrictEqual(previous, versionSet(observed))) return;
  while (low < high) {
    const middle = Math.floor((low + high) / 2);
    const candidate = await select(slot(middle));
    if (isDeepStrictEqual(previous, versionSet(candidate))) {
      low = middle + 1;
    } else {
      high = middle;
      observed = candidate;
    }
  }
  const changes = observed
    .flatMap(({ project, documents }) =>
      documents.filter(
        (document) =>
          !previous[project]?.includes(specVersionRef(document)) &&
          compareSpecTimes(document.approvedAt, previousAt) > 0
      )
    )
    .sort((a, b) => compareSpecTimes(a.approvedAt, b.approvedAt));
  const first = changes[0];
  if (!first) return;
  const scheduledAt = slot(high);
  const current = versionSet(observed);
  return {
    kind: "spec_round",
    item: specVersionRef(first),
    entry_id: prior.row.id,
    reason: "review",
    revision: {
      previous,
      current,
      previousAt,
      currentAt: scheduledAt,
      scheduledAt,
      editedAt: first.approvedAt,
    },
    arrived: first.approvedAt,
    free_at: scheduledAt,
    project: projects.find((key) => current[key]?.includes(specVersionRef(first))) ?? projects[0],
    mode: "shadow",
  };
}
