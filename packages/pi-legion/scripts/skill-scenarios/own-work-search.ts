#!/usr/bin/env bun
import { lstat, mkdtemp, readFile, realpath, rm, writeFile } from "node:fs/promises";
import path from "node:path";
import { parseArgs } from "node:util";
import type { CaptureWindow } from "./own-work-search-discovery";
import { type BasePolicy, SearchIndex } from "./own-work-search-index";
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
  parseBasePolicies,
  parseCaseManifest,
  parseLeftRecord,
  parseRecordedJudges,
  parseRefusedCases,
  type RecordedCase,
  type RecordedJudge,
  type RecordedRow,
  type RefusedCase,
  recordedActKey,
} from "./own-work-search-manifest";
import { caseId, days, kindCounts, kinds, searchMaxDays, turnKey } from "./own-work-search-model";
import { observationWindow } from "./own-work-search-observations";
import {
  prepareRecordedWindows,
  readBasePolicies,
  rebuildFromRecord,
  rebuildListed,
  recordedVerdict,
} from "./own-work-search-rebuild";
import { minimum, SearchRecord, withBasePolicy } from "./own-work-search-record";
import { type Candidate, Replay } from "./own-work-search-replay";
import { Sources, sessionStores } from "./own-work-search-sources";
import {
  type NearMiss,
  nearMissRecorder,
  synthesizeRecorderVariants,
  synthesizeVariants,
} from "./own-work-search-variants";
import { checkoutAbove } from "./production-dispatch";
import {
  type CaseScanDependencies,
  captureDispatch,
  gitleaksBinary,
  type SessionStoreEnvironment,
  scanForCredentials,
  sessionStoreRead,
} from "./rebuild";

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
  capture: CaseScanDependencies;
  judge?: Judge;
  previous?: readonly RecordedCase[];
  refused?: readonly RefusedCase[];
  /** The previous record's `## Judges` section. */
  judges?: ReadonlyMap<string, RecordedJudge>;
  /** The previous record's `## Left the record` section: each reason, by review. */
  left?: ReadonlyMap<string, string>;
  /** The previous record's `## Base policy` section, whose answers the refresh serves for each
   * base branch it holds; a listed case of a base it does not hold is not rebuilt. */
  policies?: ReadonlyMap<string, BasePolicy>;
  /** Add the historical GitHub read kinds; off preserves the recorded pre-capture case bytes. */
  historicalReads?: boolean;
};

export async function search(dir: string, date: string, options: SearchOptions) {
  const {
    previous,
    refused = [],
    capture,
    judges = new Map(),
    left = new Map(),
    policies,
    sources,
    judge = new Judge(dir),
  } = options;
  const maxDays = previous ? 1 : searchMaxDays;
  const dates = [...days(date, maxDays)];
  const previousRows: readonly RecordedRow[] = [...(previous ?? []), ...refused];
  const listed = groupRecordedCases(previousRows);
  const listedFiles = new Set(previousRows.map(({ file }) => file));
  const found = new Set<string>();
  const index = new SearchIndex(sources, policies);
  const record = new SearchRecord(dir, left, capture);
  const replay = new Replay(index, record.note, options.historicalReads);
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
  const candidateDrafts = new Set<string>();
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
      let prepared: string | undefined;
      if (options.historicalReads) {
        // Discover the day's exact windows before historical capture, without retaining its
        // candidates in RAM or calling forPull twice (which would change attempted-act gates).
        prepared = await mkdtemp(path.join(dir, "candidate-drafts."));
        candidateDrafts.add(prepared);
        const windows = new Map<string, CaptureWindow>();
        for (let start = 0; start < relevant.length; start += 4) {
          const results = await Promise.all(
            relevant.slice(start, start + 4).map((pull) => replay.forPull(pull, day))
          );
          for (const candidate of results.flat()) {
            const { window } = observationWindow(candidate.facts.turn);
            if (window) windows.set(JSON.stringify(window), window);
          }
          await writeFile(path.join(prepared, `${start}.json`), JSON.stringify(results), {
            mode: 0o600,
            flag: "wx",
          });
        }
        await prepareRecordedWindows(sources, previousRows, [...windows.values()]);
      }
      // Only one batch's evidence stays in memory. The turn keys also group acts across batches.
      for (let start = 0; start < relevant.length; start += 4) {
        const results: Candidate[][] = prepared
          ? JSON.parse(await readFile(path.join(prepared, `${start}.json`), "utf8"))
          : await Promise.all(
              relevant.slice(start, start + 4).map((pull) => replay.forPull(pull, day))
            );
        if (prepared) await rm(path.join(prepared, `${start}.json`));
        const candidates = results.flat();
        for (let offset = 0; offset < candidates.length; offset += judgeLimit) {
          const judging = candidates.slice(offset, offset + judgeLimit).map((candidate) => {
            const prior = listed.get(actKey(candidate));
            return { candidate, prior, recorded: recordedVerdict(candidate, prior, judges, left) };
          });
          // An act the record lists keeps its verdict, and one that left the record is not judged;
          // only an act it lists nowhere is judged.
          // Keep case writes, verdicts and drops in candidate order, including on a judge failure.
          const verdicts = await Promise.allSettled(
            judging.map(({ candidate, prior, recorded }) =>
              prior || recorded ? undefined : judgeCandidate(judge, candidate)
            )
          );
          for (const [i, { candidate, prior, recorded }] of judging.entries()) {
            acts++;
            const { facts } = candidate;
            if (recorded && "left" in recorded) {
              record.note(
                "left-record",
                `${facts.issue} #${facts.pull.number} ${recorded.left}: left the record.`
              );
              continue;
            }
            const key = turnKey(facts.session, facts.turn.at);
            let group = groups.get(key);
            if (!group) {
              group = new Set();
              groups.set(key, group);
            }
            group.add(`${facts.issue} #${facts.pull.number}`);
            if (recorded) record.judges.set(recorded.id, recorded);
            if (prior) {
              const read = await rebuildListed(
                index,
                replay,
                prior.filter((row) => !found.has(row.file)),
                async () => candidate,
                record.note,
                async (row, { kase, details }) => {
                  await record.writeCase(kase, details);
                  found.add(row.file);
                  if (!row.mutation) {
                    eligible[row.kind]++;
                    const kindKey = `${key}/${row.kind}`;
                    matchedKinds.add(kindKey);
                    writtenKinds.add(kindKey);
                  }
                },
                (row, reason) => {
                  record.notRebuilt.set(row.file, reason);
                }
              );
              if (!read) continue;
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
            // A fresh search admits at most ten near misses per role, one per source turn. A
            // refresh admits only an act the record lists, so it reconstructs no other act for a
            // variant; one whose `recorder` row is listed keeps that row.
            const admitted = previous
              ? !!prior && !prior.some(({ mutation }) => mutation === "recorder")
              : nearMisses.filter((item) => item.candidate.role === candidate.role).length <
                  minimum &&
                !nearMisses.some(
                  ({ candidate: { facts } }) => turnKey(facts.session, facts.turn.at) === key
                );
            const rebuiltCandidate = admitted && !!nearMissRecorder(candidate);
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
      if (prepared) {
        await rm(prepared, { recursive: true });
        candidateDrafts.delete(prepared);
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
    // Listed variants retain their source; only short kinds get new recorder variants.
    if (previous) {
      const order = new Map([...listed.keys()].map((key, i) => [key, i]));
      nearMisses.sort(
        (a, b) =>
          (order.get(actKey(a.candidate)) ?? Number.MAX_SAFE_INTEGER) -
          (order.get(actKey(b.candidate)) ?? Number.MAX_SAFE_INTEGER)
      );
      await synthesizeRecorderVariants(record, nearMisses);
    } else await synthesizeVariants(index, record, nearMisses);
  } catch (error) {
    await record.stopped();
    throw error;
  } finally {
    for (const draft of candidateDrafts) await rm(draft, { recursive: true });
    for (const row of previousRows)
      if (!found.has(row.file) && !record.notRebuilt.has(row.file))
        record.notRebuilt.set(row.file, undefined);
    await record.finish((await sources.command(["date", "-u"])).trim(), await index.basePolicies());
  }
}

/** `read` keeping its last answer: a call whose `keys` are each `===` the last call's answers that
 * call's promise. A read that fails is forgotten before its caller resumes, so the next call reads
 * again. */
function keepingLast<A extends unknown[], T>(
  read: (...args: A) => Promise<T>,
  keys: (...args: A) => readonly unknown[]
): (...args: A) => Promise<T> {
  let kept: { keys: readonly unknown[]; answer: Promise<T> } | undefined;
  return (...args) => {
    const asked = keys(...args);
    const last = kept;
    if (last?.keys.every((key, i) => key === asked[i])) return last.answer;
    const entry = { keys: asked, answer: read(...args) };
    kept = entry;
    entry.answer.catch(() => {
      if (kept === entry) kept = undefined;
    });
    return entry.answer;
  };
}

/** `capture` keeping its last Dispatch capture, by its `env` and its issue, cut and paths, and its
 * last transcript, by its session path, so the cases of one act scanned back to back make one
 * Dispatch capture and one transcript read. A read that fails is read again for the next case,
 * and each case is scanned. */
export function keepingLastReads(capture: CaseScanDependencies): CaseScanDependencies {
  return {
    dispatch: keepingLast(capture.dispatch, (env, paths, at, issue) => [
      env,
      JSON.stringify([issue, at, paths]),
    ]),
    transcript: keepingLast(capture.transcript, (sessionPath) => [sessionPath]),
    scan: capture.scan,
  };
}

/** The stage's Dispatch capture, transcript read and credential scan, for every case that the
 * search, a refresh or a record rebuild scans, keeping the last capture and transcript read
 * (`keepingLastReads`). */
function stageCapture(
  services: readonly string[],
  env: SessionStoreEnvironment
): CaseScanDependencies {
  const gitleaks = gitleaksBinary(process.env);
  return keepingLastReads({
    dispatch: captureDispatch,
    transcript: async (sessionPath) => {
      for (const service of services) {
        const transcript = await sessionStoreRead(sessionPath, env, service);
        if (transcript.trim()) return transcript;
      }
      throw new Error("The session store has no case transcript");
    },
    scan: (file) => scanForCredentials(file, gitleaks),
  });
}

if (import.meta.main) {
  const { positionals, values } = parseArgs({
    args: Bun.argv.slice(2),
    allowPositionals: true,
    options: {
      date: { type: "string" },
      record: { type: "string" },
      "add-base-policy": { type: "boolean" },
      "historical-reads": { type: "boolean" },
    },
  });
  const [dir] = positionals;
  const addBasePolicy = values["add-base-policy"] === true;
  if (
    !dir ||
    positionals.length !== 1 ||
    values.date === "" ||
    values.record === "" ||
    (addBasePolicy &&
      (values.record === undefined || values.date !== undefined || values["historical-reads"]))
  ) {
    throw new Error(
      "Usage: bun scripts/skill-scenarios/own-work-search.ts <out dir> [--record record.md] [--date YYYY-MM-DD] [--historical-reads], or <out dir> --record record.md --add-base-policy; OWN_WORK_SESSION_STORES is required"
    );
  }
  const output = await privateOutput(dir);
  const stores = sessionStores(process.env);
  const sources = new Sources(output, stores);
  if (values.record === undefined) {
    await search(output, values.date ?? new Date().toISOString().slice(0, 10), {
      capture: stageCapture(stores.services, stores.env),
      sources,
      historicalReads: values["historical-reads"],
    });
  } else {
    const text = await readFile(values.record, "utf8");
    const previous = parseCaseManifest(text);
    const refused = parseRefusedCases(text);
    if (addBasePolicy) {
      // The record as given, with one read of each base branch its rows name at their cuts.
      const { policies, unknown } = await readBasePolicies(sources, [...previous, ...refused]);
      const record = path.join(output, "record.md");
      await writeFile(record, withBasePolicy(text, policies), { mode: 0o600, flag: "wx" });
      console.log(JSON.stringify({ record, bases: [...policies.keys()], unknownBase: unknown }));
    } else {
      const policies = parseBasePolicies(text);
      if (policies === undefined)
        throw new Error(
          "The record has no Base policy section: add one with --add-base-policy, and give this command the record that writes"
        );
      const capture = stageCapture(stores.services, stores.env);
      const left = parseLeftRecord(text);
      if (values.date === undefined) {
        const { results, variants } = await rebuildFromRecord(output, sources, previous, {
          capture,
          policies,
          refused,
          left,
          historicalReads: values["historical-reads"],
        });
        console.log(
          JSON.stringify({
            matched: results.filter(({ run }) => run).length,
            notToRun: results.filter(({ run }) => !run).length,
            variants: variants.filter(({ scan }) => scan === "clean").length,
          })
        );
      } else {
        await search(output, values.date, {
          capture,
          sources,
          previous,
          refused,
          judges: parseRecordedJudges(text),
          left,
          policies,
          historicalReads: values["historical-reads"],
        });
      }
    }
  }
}
