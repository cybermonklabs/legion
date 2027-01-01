import type { ProxyConfig } from "./config.ts";
import {
  DAILY_ISSUE_DESTINATION,
  dailyKeyExpired,
  dailyReportKey,
  type PublicationRead,
  readDailyPublication,
} from "./daily-publication.ts";
import { DailyDispatchReadError, dailyReviewDispatch } from "./daily-review-dispatch.ts";
import type { DailyRunReport } from "./daily-run-report-file.ts";
import { DispatchCreateRefused } from "./dispatch-create-outcome.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import type { Ledger } from "./ledger.ts";
import { reportFilePath } from "./report-destination.ts";
import { queueFailureForWake } from "./report-wake-queue.ts";
import { runReportPath } from "./run-report-file.ts";

interface DeliveryContext {
  config: ProxyConfig;
  ledger: Ledger;
  now: Date;
  session: string;
}

type PostingState = "posting" | "post_refused" | "post_committed" | "dispatch_refused";

interface Attempt {
  key: string;
  times: Map<string, number>;
  committed?: boolean;
  refusal?: string;
}

function reportAttempts(
  records: readonly ProxyEntry[],
  day: string,
  destination: string,
  initialKey: string
) {
  const attempts = new Map<string, Attempt>();
  for (const row of records) {
    if (row.type !== "daily_report" || row.day !== day || row.destination !== destination) continue;
    switch (row.state) {
      case "posting":
      case "post_refused":
      case "post_committed":
      case "dispatch_refused": {
        const key = typeof row.key === "string" ? row.key : initialKey;
        const attempt = attempts.get(key) ?? { key, times: new Map<string, number>() };
        if (row.state === "posting" && !attempt.times.has(row.session)) {
          attempt.times.set(row.session, Date.parse(row.at));
        } else if (row.state === "post_refused") {
          attempt.times.delete(row.session);
        } else if (row.state === "post_committed") {
          attempt.committed = true;
        } else if (row.state === "dispatch_refused" && typeof row.refusal_code === "string") {
          attempt.refusal = row.refusal_code;
        }
        attempts.set(key, attempt);
        break;
      }
    }
  }
  return [...attempts.values()];
}
function unavailableDestination(error: unknown): boolean {
  return error instanceof DailyDispatchReadError && [403, 404, 410].includes(error.status);
}

export async function deliverDailyReport(
  { config, ledger, now, session }: DeliveryContext,
  saved: DailyRunReport,
  fresh: boolean
) {
  const { day } = saved;
  const records = await ledger.readDays();
  const priorRefusal = records.findLast(
    (row) => row.type === "daily_report" && row.day === day && row.state === "refused"
  );
  const opening = priorRefusal ? records.indexOf(priorRefusal) + 1 : 0;
  const retryRows = records.slice(opening);
  const retryDestination = retryRows.findLast(
    (row) => row.type === "daily_report" && row.day === day && row.state === "posting"
  )?.destination;
  let destination =
    typeof retryDestination === "string"
      ? retryDestination
      : priorRefusal
        ? config.report_to
        : saved.destination;
  const common = { type: "daily_report", kind: "proxy", day, session, actor: `agent:${session}` };
  const result = { day, acts: saved.acts };
  const settle = async (
    state: "sent" | "local" | "unknown" | "refused" | "destination_notice_pending",
    link?: string,
    failureKey?: string
  ) => {
    await ledger.append(
      newEntry({
        ...common,
        state,
        destination,
        link,
        failure_key: failureKey,
        acts: saved.acts,
        act_keys: saved.act_keys,
        correction_entry_ids: saved.correction_entry_ids,
        feedback_event_ids: saved.feedback_event_ids ?? [],
      })
    );
    return { ...result, state, link };
  };
  if (!destination) return settle("local", runReportPath());
  const marker = `daily-report-${day}`;
  const initialKey = priorRefusal
    ? dailyReportKey(destination, config.owner.email, `${marker}:${priorRefusal.id}`)
    : (saved.key ?? dailyReportKey(destination, config.owner.email, marker));
  const attempts = reportAttempts(retryRows, day, destination, initialKey);
  const attempt: Attempt = attempts.at(-1) ?? { key: initialKey, times: new Map() };
  const legacy = !fresh && !priorRefusal && attempts.length === 0;
  const senders = new Set(attempts.flatMap(({ times }) => [...times.keys()]));
  if (legacy && saved.session) senders.add(saved.session);
  const expired = [...attempt.times.values()].some((at) => dailyKeyExpired(at, now.getTime()));
  const moved = destination !== config.report_to;
  const failureContext = { at: now.toISOString(), session };
  const unconfirmed = async (state: "unknown" | "committed_unattributed") => {
    const key = `daily-report-${state}:${destination}:${day}`;
    await queueFailureForWake(config, {
      key,
      type:
        state === "unknown" ? "dispatch_publication_unknown" : "dispatch_committed_unattributed",
      ...failureContext,
      item: destination,
      message:
        state === "unknown"
          ? `Delivery of the daily report for ${day} to ${destination} is unknown.`
          : `Dispatch accepted the daily report for ${day} to ${destination}, but its receipt could not be confirmed.`,
    });
    return settle("unknown", undefined, key);
  };
  const undeliverable = async () => {
    const key = `daily-report-destination:${destination}:${day}`;
    await queueFailureForWake(config, {
      key,
      type: "destination_unavailable",
      ...failureContext,
      item: destination,
      message: `The daily report for ${day} could not be delivered to ${destination}.\n\n${saved.body}`,
    });
    return settle("destination_notice_pending", undefined, key);
  };
  if (moved && !DAILY_ISSUE_DESTINATION.test(destination)) return undeliverable();
  let transport = dailyReviewDispatch({ ...config, report_to: destination }, session);
  const readback = async () => {
    let unavailable = false;
    const recovered = await readDailyPublication(
      () => transport.readDailyReport(marker, saved.body, senders),
      {
        committed: attempt.committed,
        absenceProven: !legacy || typeof saved.session === "string",
        onReadFailure(error) {
          unavailable = destination !== config.report_to && unavailableDestination(error);
        },
      }
    );
    return { recovered, unavailable };
  };
  const settleReadback = (recovered: PublicationRead<{ link: string }>) => {
    if (recovered.state === "sent") return settle("sent", recovered.receipt.link);
    if (recovered.state === "unknown" || recovered.state === "committed_unattributed")
      return unconfirmed(recovered.state);
  };

  try {
    if (attempt.refusal) throw new DispatchCreateRefused(attempt.refusal);
    if (moved || legacy || senders.size > 0 || attempt.committed) {
      const { recovered, unavailable } = await readback();
      if (unavailable) return undeliverable();
      const settled = settleReadback(recovered);
      if (settled) return settled;
    }

    if (expired && moved) {
      destination = config.report_to;
      if (reportFilePath(destination)) return settle("local", runReportPath());
      transport = dailyReviewDispatch(config, session);
      senders.clear();
    }

    const key = expired
      ? dailyReportKey(destination, config.owner.email, `${marker}:${attempt.key}`)
      : attempt.key;
    const alreadyAttempted = !expired && attempt.times.has(session);
    const record = (state: PostingState, refusalCode?: string) =>
      ledger.append(
        newEntry({
          ...common,
          state,
          destination,
          key,
          refusal_code: refusalCode,
          feedback_event_ids: saved.feedback_event_ids ?? [],
        }),
        { ifRunning: state === "posting" }
      );
    const outcome = await transport.postDailyReport(marker, key, saved.body, {
      async beforePost() {
        if (!alreadyAttempted) await record("posting");
      },
      async recordRefusal() {
        if (!alreadyAttempted) await record("post_refused");
      },
      async recordNativeRefusal(code) {
        await record("dispatch_refused", code);
      },
      async recordCommitted() {
        await record("post_committed");
        attempt.committed = true;
      },
    });
    if (outcome) return settle("sent", outcome.link);
    senders.add(session);
    const { recovered, unavailable } = await readback();
    if (unavailable) return undeliverable();
    const settled = settleReadback(recovered);
    if (settled) return settled;
    throw new Error(`Cannot confirm the report on ${destination.slice("dispatch://".length)}`);
  } catch (error) {
    if (!(error instanceof DispatchCreateRefused)) throw error;
    const key = `daily-report-refused:${destination}:${day}`;
    await queueFailureForWake(config, {
      key,
      type: "write_refused",
      ...failureContext,
      item: destination,
      message: `Dispatch refused the daily report for ${day} to ${destination} (${error.code}).`,
    });
    return settle("refused", undefined, key);
  }
}
