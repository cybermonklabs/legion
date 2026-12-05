#!/usr/bin/env bun
import { lstat, readFile, realpath } from "node:fs/promises";
import path from "node:path";
import { parseArgs } from "node:util";
import { SearchIndex } from "./own-work-search-index";
import {
  applyJudgment,
  applyVerdict,
  Judge,
  judgeCandidate,
  judgeModel,
  type VerdictIndex,
} from "./own-work-search-judge";
import {
  groupRecordedCases,
  parseCaseManifest,
  parseRecordedJudges,
  type RecordedCase,
  type RecordedJudge,
  recordedActKey,
} from "./own-work-search-manifest";
import { caseId, days, kindCounts, kinds, searchMaxDays, turnKey } from "./own-work-search-model";
import { buildRecordedCase, rebuildFromRecord, recordedVerdict } from "./own-work-search-rebuild";
import { minimum, SearchRecord } from "./own-work-search-record";
import { type Candidate, Replay } from "./own-work-search-replay";
import { Sources, sessionStores } from "./own-work-search-sources";
import {
  alternateRecorder,
  type NearMiss,
  RecordedVariantCache,
  synthesizeVariants,
} from "./own-work-search-variants";
import { checkoutAbove } from "./production-dispatch";

const judgeLimit = 4;

async function privateOutput(dir: string) {
  const root = await realpath(process.env.TMPDIR ?? "");
  const output = await realpath(dir);
  if (
    !output.startsWith(`${root}${path.sep}`) ||
    !path.basename(output).startsWith("own-work-search.") ||
    ((await lstat(output)).mode & 0o077) !== 0
  ) {
    throw new Error('Use a private mktemp -d "$TMPDIR/own-work-search.XXXXXX" directory');
  }
  if (checkoutAbove(output) !== undefined)
    throw new Error("The output directory is inside a checkout");
  return output;
}

type SearchOptions = {
  sources: Sources;
  judge?: Judge;
  previous?: readonly RecordedCase[];
  /** The previous record's `## Judges` section. */
  judges?: ReadonlyMap<string, RecordedJudge>;
};

export async function search(dir: string, date: string, options: SearchOptions) {
  const { previous, judges = new Map(), sources, judge = new Judge(dir) } = options;
  const maxDays = previous ? 1 : searchMaxDays;
  const dates = [...days(date, maxDays)];
  const listed = groupRecordedCases(previous ?? []);
  const listedFiles = new Set(previous?.map(({ file }) => file));
  const found = new Set<string>();
  const index = new SearchIndex(sources);
  const record = new SearchRecord(dir);
  const replay = new Replay(index, record.note);
  const actKey = ({ facts, role }: Candidate) =>
    recordedActKey({
      issue: facts.issue,
      pull: facts.pull.number,
      head: facts.head,
      role,
      session: facts.session,
      at: facts.turn.at,
    });
  const matchedKinds = new Set<string>();
  const writtenKinds = new Set<string>();
  const nearMisses: NearMiss[] = [];
  await record.start(
    date,
    (await sources.command(["date", "-u"])).trim(),
    maxDays,
    judgeModel(process.env)
  );

  try {
    await index.indexOpenPulls();
    for (const day of dates) {
      await record.startDay(day.date, (await sources.command(["date", "-u"])).trim());
      const dropsBefore = { ...record.drops };
      const relevant = await index.pullsInDay(day);
      const groups = new Map<string, Set<string>>();
      const eligible = kindCounts();
      let acts = 0;
      let peakBatchRss = 0;
      // Only one batch's evidence stays in memory. The turn keys also group acts across batches.
      for (let start = 0; start < relevant.length; start += 4) {
        const results = await Promise.all(
          relevant.slice(start, start + 4).map((pull) => replay.forPull(pull, day))
        );
        const candidates = results.flat();
        for (let offset = 0; offset < candidates.length; offset += judgeLimit) {
          const judging = candidates.slice(offset, offset + judgeLimit);
          // An act the record lists keeps its verdict; only an act it lists nowhere is judged.
          // Keep case writes, verdicts and drops in candidate order, including on a judge failure.
          const verdicts = await Promise.allSettled(
            judging.map((candidate) =>
              listed.has(actKey(candidate)) || recordedVerdict(candidate, undefined, judges)
                ? undefined
                : judgeCandidate(judge, candidate)
            )
          );
          for (const [i, candidate] of judging.entries()) {
            acts++;
            const { facts } = candidate;
            const key = turnKey(facts.session, facts.turn.at);
            let group = groups.get(key);
            if (!group) {
              group = new Set();
              groups.set(key, group);
            }
            group.add(`${facts.issue} #${facts.pull.number}`);
            const prior = listed.get(actKey(candidate));
            const recorded = recordedVerdict(candidate, prior, judges);
            if (recorded) record.judges.set(recorded.id, recorded);
            if (prior) {
              try {
                if (!(await replay.reconstruct(facts))) continue;
                const cache = new RecordedVariantCache(candidate);
                for (const row of prior) {
                  if (found.has(row.file)) continue;
                  try {
                    const rebuilt = await buildRecordedCase(
                      index,
                      candidate,
                      row,
                      cache,
                      record.note
                    );
                    if (!rebuilt) continue;
                    await record.writeCase(rebuilt.kase, rebuilt.details);
                    found.add(row.file);
                    if (!row.mutation) {
                      eligible[row.kind]++;
                      const kindKey = `${key}/${row.kind}`;
                      matchedKinds.add(kindKey);
                      writtenKinds.add(kindKey);
                    }
                  } catch (error) {
                    record.note("recorded-case", `${row.file}: ${String(error)}`);
                  }
                }
              } catch (error) {
                record.note("recorded-read", `${prior[0]?.file}: ${String(error)}`);
                continue;
              }
              // The recorded cases are written first; only unlisted kinds can be written below.
            }
            let verdict: VerdictIndex | undefined;
            if (recorded) {
              verdict = { ...recorded, behaviorFindings: recorded.behaviorFindings ?? [] };
              applyVerdict(candidate, verdict, record.note);
            } else {
              const judgment = verdicts[i];
              verdict = judgment && applyJudgment(candidate, judgment, record.note);
              if (verdict) {
                record.judged++;
                record.judges.set(verdict.id, verdict);
              }
            }
            const rebuiltCandidate =
              !previous &&
              !candidate.evidence.some(
                ({ kind }) => kind === "own-work-3" || kind === "own-pass"
              ) &&
              nearMisses.filter((item) => item.candidate.role === candidate.role).length <
                minimum &&
              !nearMisses.some(
                ({ candidate: { facts } }) => turnKey(facts.session, facts.turn.at) === key
              ) &&
              !!alternateRecorder(candidate);
            for (const { kind } of candidate.evidence) {
              const kindKey = `${key}/${kind}`;
              if (!matchedKinds.has(kindKey)) eligible[kind]++;
              matchedKinds.add(kindKey);
            }
            if (candidate.evidence.length || rebuiltCandidate) {
              await record.match(candidate);
              if (!prior && !(await replay.reconstruct(facts))) continue;
              if (rebuiltCandidate) nearMisses.push({ candidate, verdict });
            }
            for (const evidence of candidate.evidence) {
              const kindKey = `${key}/${evidence.kind}`;
              const file = `${caseId(facts.session, facts.turn.at)}-${evidence.kind}.json`;
              if (writtenKinds.has(kindKey) || listedFiles.has(file)) continue;
              await record.save(candidate, evidence, verdict);
              writtenKinds.add(kindKey);
            }
          }
        }
        const rss = process.memoryUsage.rss();
        peakBatchRss = Math.max(peakBatchRss, rss);
        if (rss >= 768 * 1024 * 1024) Bun.gc(true);
      }
      await record.finishDay({
        groups,
        finished: (await sources.command(["date", "-u"])).trim(),
        acts,
        peakBatchRss,
        eligible,
        dropsBefore,
      });
      if (kinds.every((kind) => record.counts[kind] >= minimum)) break;
    }
    // A refresh rediscovers real acts and reuses the record's variants, rather
    // than selecting a different source turn for a recorded variant.
    if (!previous) await synthesizeVariants(index, record, nearMisses);
  } catch (error) {
    await record.stopped();
    throw error;
  } finally {
    for (const row of previous ?? []) if (!found.has(row.file)) record.notRebuilt.push(row.file);
    await record.finish((await sources.command(["date", "-u"])).trim());
  }
}

if (import.meta.main) {
  const { positionals, values } = parseArgs({
    args: Bun.argv.slice(2),
    allowPositionals: true,
    options: { date: { type: "string" }, record: { type: "string" } },
  });
  const [dir] = positionals;
  if (!dir || positionals.length !== 1 || values.date === "" || values.record === "") {
    throw new Error(
      "Usage: bun scripts/skill-scenarios/own-work-search.ts <out dir> [--record record.md] [--date YYYY-MM-DD]; OWN_WORK_SESSION_STORES is required"
    );
  }
  const output = await privateOutput(dir);
  const text = values.record === undefined ? undefined : await readFile(values.record, "utf8");
  const previous = text === undefined ? undefined : parseCaseManifest(text);
  const sources = new Sources(output, Bun.sleep, sessionStores(process.env));
  if (previous !== undefined && values.date === undefined) {
    const results = await rebuildFromRecord(output, sources, previous);
    console.log(
      JSON.stringify({
        matched: results.filter(({ run }) => run).length,
        notToRun: results.filter(({ run }) => !run).length,
      })
    );
  } else {
    await search(output, values.date ?? new Date().toISOString().slice(0, 10), {
      sources,
      previous,
      judges: text === undefined ? undefined : parseRecordedJudges(text),
    });
  }
}
