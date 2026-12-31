import { KINDS, type ProxyConfig } from "./config.ts";
import {
  type ModeHoldFailure,
  modeHoldFailures,
  type UnattributedAsk,
} from "./daily-mode-hold-failures.ts";
import { scopedOverturns } from "./daily-overturns.ts";
import { newEntry } from "./entry.ts";
import { stopIsCurrent } from "./judge-work.ts";
import type { Ledger } from "./ledger.ts";
import { isolatedReportOrigin } from "./report-destination.ts";
import { appendRunReport, runReportPath } from "./run-report-file.ts";

export interface ModeHoldAnswer {
  id: string;
  by: string;
  token?: string;
  answeredAt: string;
  selected: readonly string[];
  link: string;
}

interface ModeHoldDelivery {
  openAsk(input: {
    key: string;
    question: string;
    options: readonly string[];
    onCommittedUnattributed?(requestKey: string): Promise<void>;
    onUnknown?(requestKey: string): Promise<void>;
  }): Promise<{ id: string; link: string } | undefined>;
  postReport(key: string, body: string): Promise<{ link: string }>;
  readAsk(id: string): Promise<ModeHoldAnswer | undefined>;
}

export interface ModeHoldInput {
  config: ProxyConfig;
  ledger: Ledger;
  now: Date;
  session: string;
  delivery: ModeHoldDelivery;
  localOnly?: boolean;
  reportFailure?: (failure: ModeHoldFailure) => Promise<void>;
}

const RESUME = "Resume decide";
const KEEP_SHADOW = "Keep shadow";

export async function reconcileModeHolds({
  config,
  ledger,
  now,
  session,
  delivery,
  localOnly = false,
  reportFailure,
}: ModeHoldInput) {
  const records = await ledger.readDays();
  const at = now.toISOString();
  if (stopIsCurrent(records)) return;
  const askDestination = JSON.stringify([
    isolatedReportOrigin(),
    config.report_to,
    config.owner.email.toLowerCase(),
  ]);
  for (const kind of KINDS) {
    const overturns = scopedOverturns(records, kind, config.owner.email, now.getTime());
    const holds = records.filter(
      (entry) =>
        entry.kind === kind &&
        ["mode_hold", "mode_hold_cleared", "mode_hold_ask", "mode_hold_notice"].includes(entry.type)
    );
    for (const project of new Set([...overturns.keys(), ...holds.map((row) => row.project)])) {
      const history = holds.filter((row) => row.project === project);
      const latest = history.findLast(
        (entry) => entry.type === "mode_hold" || entry.type === "mode_hold_cleared"
      );
      const append = (type: string, fields: Record<string, unknown>) =>
        ledger.append(
          newEntry({ ...fields, kind, type, project, at, session, actor: `agent:${session}` })
        );
      const failures = modeHoldFailures(append, reportFailure);
      await failures.retryPending(history);
      const scope = project ? "project" : "owner";
      const location = project ? `in ${project}` : "across your projects";
      const used = new Set(
        history
          .filter((entry) => entry.type === "mode_hold")
          .flatMap((entry) => (Array.isArray(entry.overturn_ids) ? entry.overturn_ids : []))
      );
      let hold = latest?.type === "mode_hold" ? latest : undefined;
      if (!hold) {
        const after = latest ? Date.parse(latest.at) : -Infinity;
        const corrections = [];
        for (const pair of overturns.get(project) ?? []) {
          if (pair.time <= after || used.has(pair.act.id)) continue;
          corrections.push(pair);
          used.add(pair.act.id);
          if (corrections.length === 2) break;
        }
        if (corrections.length < 2) continue;
        hold = await append("mode_hold", {
          scope,
          state: "shadow",
          reason: corrections.some(({ scope }) => !scope.known)
            ? "A confirmed act lacks a usable scope for its qualifying round."
            : undefined,
          overturn_ids: corrections.map(({ act }) => act.id),
          correction_ids: corrections.map(({ answer }) => answer.id),
        });
      }
      const holdId = hold.id;
      const key = `mode-hold-${holdId}`;
      const checkpoints = history.filter(
        (entry) => entry.hold_id === holdId && entry.state !== "failure_queued"
      );
      const savedAsk = checkpoints.findLast((entry) => entry.type === "mode_hold_ask");
      const message = `The proxy moved ${kind} to shadow ${location} after you overturned two acts within seven days.`;
      const failureContext = {
        holdId,
        key,
        holdMessage: message,
        askDestination,
        item: config.report_to,
      };
      let ask: { id: string; link: string } | undefined;
      if (typeof savedAsk?.ask_id === "string" && typeof savedAsk.ask_link === "string") {
        ask = { id: savedAsk.ask_id, link: savedAsk.ask_link };
      }
      if (localOnly && !ask) {
        if (!savedAsk && !checkpoints.some((entry) => entry.type === "mode_hold_notice")) {
          await appendRunReport({ type: "mode_hold_notice", at, hold_id: hold.id, body: message });
          await append("mode_hold_notice", {
            hold_id: hold.id,
            state: "local",
            link: runReportPath(),
          });
        }
        continue;
      }
      if (!ask) {
        if (
          savedAsk?.state === "dispatch_refused" ||
          (savedAsk?.ask_destination !== undefined && savedAsk.ask_destination !== askDestination)
        )
          continue;
        if (stopIsCurrent(await ledger.readDays())) return;
        let unattributed: UnattributedAsk | undefined;
        try {
          ask = await delivery.openAsk({
            key,
            question: `${message}\n\nShould the proxy resume decide for ${kind} ${location}?`,
            options: [RESUME, KEEP_SHADOW],
            async onCommittedUnattributed(requestKey) {
              unattributed = { state: "committed_unattributed", requestKey };
            },
            async onUnknown(requestKey) {
              unattributed = { state: "unknown", requestKey };
            },
          });
        } catch (error) {
          await failures.recordError(failureContext, "mode_hold_ask", error);
          continue;
        }
        if (!ask) {
          if (unattributed && !savedAsk) {
            await failures.record(failureContext, "mode_hold_ask", unattributed);
          }
          continue;
        }
        await append("mode_hold_ask", { hold_id: hold.id, ask_id: ask.id, ask_link: ask.link });
      }
      if (
        !localOnly &&
        config.report_to &&
        !checkpoints.some((entry) => entry.type === "mode_hold_notice" && entry.state !== "local")
      ) {
        if (stopIsCurrent(await ledger.readDays())) return;
        let notice: { link: string } | undefined;
        try {
          notice = await delivery.postReport(
            key,
            `${message}\n\n[Answer the mode hold ask](${ask.link}).`
          );
        } catch (error) {
          await failures.recordError(
            { ...failureContext, item: ask.link },
            "mode_hold_notice",
            error
          );
        }
        if (notice) await append("mode_hold_notice", { hold_id: hold.id, link: notice.link });
      }
      if (stopIsCurrent(await ledger.readDays())) return;
      const answer = await delivery.readAsk(ask.id).catch(() => undefined);
      if (
        !answer ||
        answer.token !== undefined ||
        answer.by.toLowerCase() !== config.owner.email.toLowerCase() ||
        answer.selected.length !== 1 ||
        answer.selected[0] !== RESUME
      )
        continue;
      const answeredAt = Date.parse(answer.answeredAt);
      if (!(answeredAt >= Date.parse(hold.at) && answeredAt <= now.getTime())) continue;
      await append("mode_hold_cleared", {
        scope,
        hold_id: hold.id,
        ask_id: ask.id,
        answer_id: answer.id,
        answer_link: ask.link,
        answered_at: answer.answeredAt,
      });
    }
  }
}
