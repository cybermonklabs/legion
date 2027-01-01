import { randomUUID } from "node:crypto";
import { isDeepStrictEqual } from "node:util";
import { type DispatchRead, readAsDispatchOwner } from "../kinds/dispatch/transport.ts";
import { dispatchCreateKey } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import { type Ledger, stopIsCurrent } from "./ledger.ts";
import { queueFailureForWake } from "./report-wake-queue.ts";
import { appendRunReport, appendRunReportOnce } from "./run-report-file.ts";
import { sampleOpeningAdmission } from "./sample-admission.ts";
import { prepareSampleCandidate } from "./sample-candidates.ts";
import { type SampleDispatchRuntime, sampleDispatch } from "./sample-dispatch-port.ts";
import { readSampleJournal } from "./sample-journal.ts";
import { sampleJournalPath, withSampleJournalFile } from "./sample-journal-file.ts";
import { drawKey, identityOf, sampleIdentityKey, samplingPopulation } from "./sample-population.ts";
import type { SampleCandidate, SampleJournalRecord } from "./sample-types.ts";
import { runSampleWake } from "./sample-wake.ts";
import { recordWakeSampleDraws } from "./sample-wake-draw.ts";
import { completedSampleCohorts } from "./sample-wake-verdicts.ts";

interface ActiveSampleWake {
  config: ProxyConfig;
  ledger: Ledger;
  now: Date;
  session: string;
}

interface SampleWakeAdapterOptions {
  dispatch: SampleDispatchRuntime;
  journalPath?(config: ProxyConfig): string | Promise<string>;
  readSource?: DispatchRead;
  random?: () => number;
  clock?: () => string;
}

function reportSampleDiagnostic(record: Record<string, unknown>): Promise<void> {
  return appendRunReport(record, { lockWaitSeconds: 0 }).catch(() => undefined);
}

export function createSampleWakeAdapter(options: SampleWakeAdapterOptions) {
  const readSource = options.readSource ?? readAsDispatchOwner;
  return {
    async beforeWork(input: ActiveSampleWake): Promise<readonly string[]> {
      const { config, ledger, now, session } = input;
      if (!config.report_to) throw new Error("The owner proxy config requires report_to");
      const issue = /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)$/.exec(config.report_to)?.[1];
      const path = await (options.journalPath?.(config) ?? sampleJournalPath(config.path));
      return withSampleJournalFile(path, async (journal) => {
        const stored = await journal.read();
        const prior = readSampleJournal(stored);
        const sampleAsks = new Set(await journal.receiptedAsks());
        for (const { sample } of prior.opened) sampleAsks.add(sample.ask);
        if (stopIsCurrent(await ledger.readDays())) return [...sampleAsks];
        const recorded = new Set(
          [...prior.populations.values()].flatMap(({ eligible }) => [...eligible.keys()])
        );
        await recordWakeSampleDraws(input, options.random, sampleAsks, recorded);
        const staged: SampleJournalRecord[] = [];
        const candidates: SampleCandidate[] = [];
        const snapshot = await ledger.readDays();
        const cohorts = [...completedSampleCohorts(snapshot)];
        for (const cohort of cohorts) {
          const { wakeId, wokeAt, share } = cohort;
          const previous = prior.populations.get(wakeId);
          const draws = cohort.draws.filter(({ item }) => {
            const key = sampleIdentityKey(item);
            return previous?.eligible.has(key) || !recorded.has(key);
          });
          if (!cohort.complete || draws.length === 0) continue;
          const selected = draws.filter(({ draw }) => draw.sampled);
          const savedPopulation = previous?.record;
          if (!prior.selections.has(wakeId)) {
            const population = samplingPopulation({
              wakeId,
              wokeAt,
              share,
              items: draws.map(({ item }) => item),
            });
            if (savedPopulation && !isDeepStrictEqual(savedPopulation, population)) {
              throw new Error(
                `Interrupted sampling wake ${wakeId} no longer matches its population`
              );
            }
            if (!savedPopulation) staged.push(population);
            staged.push({
              type: "selection",
              wakeId,
              selected: selected.map(({ item }) => identityOf(item)),
            });
          }
          if (!issue) continue;
          for (const draw of selected) {
            if (prior.fixed.has(drawKey(wakeId, draw.item))) continue;
            try {
              candidates.push(await prepareSampleCandidate(draw, config, snapshot, readSource));
            } catch {
              await reportSampleDiagnostic({
                type: "sample_evidence_unavailable",
                at: now.toISOString(),
                item: draw.item.key,
              });
            }
          }
        }
        const replay = staged.length ? readSampleJournal([...stored, ...staged]) : prior;
        if (staged.length) await journal.appendAll(staged);
        const opened = new Set(
          replay.opened.map(({ wakeId, sample }) => drawKey(wakeId, sample.item))
        );
        let unknown = await journal.recoverUnknownRequests({ includeInterrupted: true });
        const pending = [...replay.selections].some(([wakeId, items]) =>
          items.some((item) => {
            const key = drawKey(wakeId, item);
            return !opened.has(key) && !unknown.draws.has(key) && replay.fixed.has(key);
          })
        );
        const unanswered = replay.opened.some(({ sample }) => !replay.settled.has(sample.ask));
        if (issue && (candidates.length || pending || unanswered)) {
          try {
            const checkBeforeOpen = sampleOpeningAdmission(config, ledger, journal, readSource);
            const transport = await sampleDispatch(
              session,
              journal,
              checkBeforeOpen,
              options.dispatch
            );
            const result = await runSampleWake(
              {
                wakeId: randomUUID(),
                wokeAt: now.toISOString(),
                share: config.sample,
                owner: config.owner.email,
                issue,
                authScope: transport.authScope,
                session,
                candidates,
                recordedOnly: true,
              },
              {
                journal,
                dispatch: transport.dispatch,
                now: options.clock,
              }
            );
            for (const { ask } of result.opened) sampleAsks.add(ask);
            const blocked = result.blocked.filter(
              ({ needs }) => needs !== "dispatch_ask_by_request_key"
            );
            if (blocked.length) {
              await reportSampleDiagnostic({
                type: "sample_blocked",
                at: now.toISOString(),
                items: blocked,
              });
            }
          } catch {
            await reportSampleDiagnostic({
              type: "sample_delivery_unavailable",
              at: now.toISOString(),
            });
          }
          for (const ask of await journal.receiptedAsks()) sampleAsks.add(ask);
          unknown = await journal.recoverUnknownRequests();
        }
        for (const { request, unconfirmed } of unknown.pendingReports) {
          try {
            const { key, identity, wakeId } = request;
            const cohort = replay.populations.get(wakeId);
            if (!cohort) throw new Error("Unknown sample request has no recorded draw date");
            const drawDate = new Date(cohort.record.wokeAt).toISOString().slice(0, 10);
            const noticeKey = dispatchCreateKey("sample-ask-unknown-notice", key);
            const drawId = noticeKey.slice("owner-proxy:".length);
            const failureType = unconfirmed
              ? "dispatch_create_unknown"
              : "dispatch_committed_unattributed";
            const at = now.toISOString();
            await appendRunReportOnce(
              {
                type: "report",
                kind: "proxy",
                state: unconfirmed ? "unknown" : "committed_unattributed",
                failure_type: failureType,
                failure_key: key,
                failure_item: identity.key,
                sampling_wake_id: wakeId,
                sampling_draw_id: drawId,
                sampling_draw_date: drawDate,
                write_operation: "sample_ask_create",
                at,
              },
              0
            );
            const draw = `sample draw ${drawId} on ${drawDate}`;
            const queued = await queueFailureForWake(
              config,
              {
                type: failureType,
                kind: "dispatch",
                key: noticeKey,
                item: draw,
                at,
                message: unconfirmed
                  ? `Dispatch has no verified creation outcome for ${draw}.`
                  : `Dispatch committed the ask for ${draw} without a verifiable receipt.`,
              },
              0
            );
            if (queued) await journal.append({ type: "unknown_reported", wakeId, identity, key });
          } catch {
            break;
          }
        }
        return [...sampleAsks];
      });
    },
  };
}
