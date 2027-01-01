import { dispatchCreateKey } from "./commands.ts";
import { KINDS, type ProxyConfig } from "./config.ts";
import {
  type ModeHoldFailure,
  modeHoldFailures,
  type UnattributedAsk,
} from "./daily-mode-hold-failures.ts";
import { scopedOverturns } from "./daily-overturns.ts";
import { DAILY_ISSUE_DESTINATION, dailyReportKey } from "./daily-publication.ts";
import { DispatchCreateRefused } from "./dispatch-create-outcome.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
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
    readOnly?: boolean;
    recoverUnknown?: boolean;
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
  deliveryAt?(destination: string): ModeHoldDelivery;
  localOnly?: boolean;
  reportFailure?: (failure: ModeHoldFailure) => Promise<void>;
}

const RESUME = "Resume decide";
const KEEP_SHADOW = "Keep shadow";

function savedDestination(row: ProxyEntry): unknown[] | undefined {
  if (typeof row.ask_destination !== "string") return;
  try {
    const value: unknown = JSON.parse(row.ask_destination);
    if (Array.isArray(value) && value.length === 3) return value;
  } catch {
    return;
  }
}

export async function reconcileModeHolds({
  config,
  ledger,
  now,
  session,
  delivery,
  deliveryAt,
  localOnly = false,
  reportFailure,
}: ModeHoldInput) {
  const records = await ledger.readDays();
  const at = now.toISOString();
  if (stopIsCurrent(records)) return;
  const origin = isolatedReportOrigin() ?? null;
  const owner = config.owner.email.toLowerCase();
  const destinationIdentity = (destination: string | undefined) =>
    JSON.stringify([origin, destination, owner]);
  const pinnedDestination = (row: ProxyEntry): string | undefined | null => {
    if (row.ask_destination === undefined) {
      const link = typeof row.ask_link === "string" ? row.ask_link : "";
      return /^(dispatch:\/\/[A-Z][A-Z0-9]*-\d+)\/ask\//.exec(link)?.[1] ?? config.report_to;
    }
    const [savedOrigin, destination, savedOwner] = savedDestination(row) ?? [];
    if (savedOrigin !== origin || savedOwner !== owner) return null;
    if (destination === null) return undefined;
    return typeof destination === "string" && DAILY_ISSUE_DESTINATION.test(destination)
      ? destination
      : null;
  };
  const atDestination = (destination: string | undefined | null) => {
    if (destination === null) return;
    return destination && destination !== config.report_to ? deliveryAt?.(destination) : delivery;
  };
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
      const failures = modeHoldFailures(append, history, reportFailure);
      await failures.retryPending();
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
      const firstKey = `mode-hold-${holdId}`;
      const checkpoints = history.filter(
        (entry) =>
          entry.hold_id === holdId &&
          entry.state !== "failure_pending" &&
          entry.state !== "failure_queued"
      );
      const savedAsk = checkpoints.findLast((entry) => entry.type === "mode_hold_ask");
      const savedNotice = checkpoints.findLast(
        (entry) => entry.type === "mode_hold_notice" && entry.state !== "local"
      );
      const refusal = savedAsk?.state === "dispatch_refused" ? savedAsk : undefined;
      const pinnedAsk = refusal ? undefined : savedAsk;
      const key =
        typeof pinnedAsk?.publication_key === "string"
          ? pinnedAsk.publication_key
          : refusal
            ? `${firstKey}-${refusal.id}`
            : firstKey;
      const askTarget = pinnedAsk ? pinnedDestination(pinnedAsk) : config.report_to;
      const askDelivery = atDestination(askTarget);
      const askKey =
        typeof pinnedAsk?.request_key === "string"
          ? pinnedAsk.request_key
          : dispatchCreateKey("daily-ask", askTarget ?? "", owner, key);
      const message = `The proxy moved ${kind} to shadow ${location} after you overturned two acts within seven days.`;
      const publication = (
        destination: string | undefined,
        requestKey: string,
        publicationKey = key
      ) => ({
        hold_id: holdId,
        ask_destination: destinationIdentity(destination),
        publication_key: publicationKey,
        request_key: requestKey,
      });
      const askContext = {
        holdId,
        publicationKey: key,
        requestKey: askKey,
        holdMessage: message,
        askDestination: destinationIdentity(askTarget ?? undefined),
        item: askTarget ?? undefined,
      };
      let ask: { id: string; link: string } | undefined;
      if (typeof pinnedAsk?.ask_id === "string" && typeof pinnedAsk.ask_link === "string") {
        ask = { id: pinnedAsk.ask_id, link: pinnedAsk.ask_link };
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
      if (!askDelivery || askTarget === null) continue;
      if (!ask) {
        if (refusal) {
          const refusedDestination = savedDestination(refusal)?.[1] ?? refusal.failure_item;
          if (typeof refusedDestination !== "string" || refusedDestination === askTarget) continue;
        }
        if (stopIsCurrent(await ledger.readDays())) return;
        const checkpoint = publication(askTarget, askKey);
        if (!pinnedAsk) await append("mode_hold_ask", { ...checkpoint, state: "attempting" });
        const readOnly = pinnedAsk?.state === "committed_unattributed";
        const recoveringUnknown = pinnedAsk?.state === "unknown";
        let unattributed: UnattributedAsk | undefined;
        try {
          ask = await askDelivery.openAsk({
            key,
            question: `${message}\n\nShould the proxy resume decide for ${kind} ${location}?`,
            options: [RESUME, KEEP_SHADOW],
            readOnly,
            recoverUnknown: true,
            async onCommittedUnattributed(requestKey) {
              unattributed = { state: "committed_unattributed", requestKey };
            },
            async onUnknown(requestKey) {
              unattributed = { state: "unknown", requestKey };
            },
          });
        } catch (error) {
          if (recoveringUnknown && error instanceof DispatchCreateRefused) {
            await append("mode_hold_ask", {
              ...checkpoint,
              state: "dispatch_refused",
              refusal_code: error.code,
            });
          } else if (!recoveringUnknown && !readOnly) {
            await failures.recordError(askContext, "mode_hold_ask", error);
          }
          continue;
        }
        if (!ask) {
          if (unattributed && !readOnly) {
            if (!recoveringUnknown) {
              await failures.recordOutcome(askContext, "mode_hold_ask", unattributed);
            } else if (unattributed.state === "committed_unattributed") {
              await append("mode_hold_ask", {
                ...checkpoint,
                state: unattributed.state,
                request_key: unattributed.requestKey,
              });
            }
          }
          continue;
        }
        await append("mode_hold_ask", { ...checkpoint, ask_id: ask.id, ask_link: ask.link });
      }
      const noticeTarget = savedNotice ? pinnedDestination(savedNotice) : askTarget;
      if (!localOnly && noticeTarget && (!savedNotice || savedNotice.state === "attempting")) {
        const noticeDelivery = atDestination(noticeTarget);
        if (noticeDelivery) {
          if (stopIsCurrent(await ledger.readDays())) return;
          const noticePublicationKey =
            typeof savedNotice?.publication_key === "string" ? savedNotice.publication_key : key;
          const noticeKey = dailyReportKey(noticeTarget, owner, noticePublicationKey);
          const checkpoint = publication(noticeTarget, noticeKey, noticePublicationKey);
          if (!savedNotice)
            await append("mode_hold_notice", { ...checkpoint, state: "attempting" });
          let notice: { link: string } | undefined;
          try {
            notice = await noticeDelivery.postReport(
              noticePublicationKey,
              `${message}\n\n[Answer the mode hold ask](${ask.link}).`
            );
          } catch (error) {
            await failures.recordError(
              {
                ...askContext,
                publicationKey: noticePublicationKey,
                requestKey: noticeKey,
                askDestination: checkpoint.ask_destination,
                item: ask.link,
              },
              "mode_hold_notice",
              error
            );
          }
          if (notice) await append("mode_hold_notice", { ...checkpoint, link: notice.link });
        }
      }
      if (stopIsCurrent(await ledger.readDays())) return;
      let answer: ModeHoldAnswer | undefined;
      try {
        answer = await askDelivery.readAsk(ask.id);
      } catch (error) {
        await failures.recordAnswerReadError({ ...askContext, item: ask.link }, error);
        continue;
      }
      if (
        !answer ||
        answer.token !== undefined ||
        answer.by.toLowerCase() !== owner ||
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
