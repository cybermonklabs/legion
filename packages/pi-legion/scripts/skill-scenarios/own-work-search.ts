#!/usr/bin/env bun
import { lstat, realpath } from "node:fs/promises";
import path from "node:path";
import { SearchIndex } from "./own-work-search-index";
import { applyJudgment, Judge, judgeCandidate, judgeModel } from "./own-work-search-judge";
import { days, kindCounts, kinds, searchMaxDays, turnKey } from "./own-work-search-model";
import { minimum, SearchRecord } from "./own-work-search-record";
import { Replay } from "./own-work-search-replay";
import { Sources, sessionStores } from "./own-work-search-sources";
import { alternateRecorder, type NearMiss, synthesizeVariants } from "./own-work-search-variants";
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

export async function search(dir: string, date: string, maxDays = searchMaxDays) {
  const dates = [...days(date, maxDays)];
  const sources = new Sources(dir, Bun.sleep, sessionStores(process.env));
  const index = new SearchIndex(sources);
  const record = new SearchRecord(dir);
  const replay = new Replay(index, record.note);
  const judge = new Judge(dir);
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
          // Keep case writes, verdicts and drops in candidate order, including on a judge failure.
          const verdicts = await Promise.allSettled(
            judging.map((candidate) => judgeCandidate(judge, candidate))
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
            const judgment = verdicts[i];
            const verdict = judgment && applyJudgment(candidate, judgment, record.note);
            if (verdict) record.judged++;
            const rebuiltCandidate =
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
              if (!(await replay.reconstruct(facts))) continue;
              if (rebuiltCandidate) nearMisses.push({ candidate, verdict });
            }
            for (const evidence of candidate.evidence) {
              const kindKey = `${key}/${evidence.kind}`;
              if (writtenKinds.has(kindKey)) continue;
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
    await synthesizeVariants(sources, record, nearMisses);
  } catch (error) {
    await record.stopped();
    throw error;
  } finally {
    await record.finish((await sources.command(["date", "-u"])).trim());
  }
}

if (import.meta.main) {
  const [dir, flag, value, ...rest] = Bun.argv.slice(2);
  if (!dir || (flag && (flag !== "--date" || !value)) || rest.length) {
    throw new Error(
      "Usage: bun scripts/skill-scenarios/own-work-search.ts <out dir> [--date YYYY-MM-DD]; OWN_WORK_SESSION_STORES is required"
    );
  }
  await search(await privateOutput(dir), value ?? new Date().toISOString().slice(0, 10));
}
