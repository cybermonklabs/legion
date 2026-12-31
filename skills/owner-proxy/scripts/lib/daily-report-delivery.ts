import type { ProxyConfig } from "./config.ts";
import { type DailyFailure, queueDailyFailure } from "./daily-failure-queue.ts";
import {
  DAILY_REQUEST_KEY_TTL_MS,
  DailyDispatchReadError,
  dailyReportKey,
  dailyReviewDispatch,
} from "./daily-review-dispatch.ts";
import { DispatchCreateRefused } from "./dispatch-create-outcome.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import type { Ledger } from "./ledger.ts";
import { type DailyRunReport, runReportPath } from "./run-report-file.ts";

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

function reportAttempts(records: readonly ProxyEntry[], saved: DailyRunReport, initialKey: string) {
  const attempts = new Map<string, Attempt>();
  for (const row of records) {
    if (
      row.type !== "daily_report" ||
      row.day !== saved.day ||
      row.destination !== saved.destination
    )
      continue;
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
  if (error instanceof DailyDispatchReadError) return [403, 404, 410].includes(error.status);
  return (
    error instanceof DispatchCreateRefused &&
    ["FORBIDDEN", "NOT_FOUND", "ISSUE_NOT_FOUND"].includes(error.code)
  );
}

export async function deliverDailyReport(
  { config, ledger, now, session }: DeliveryContext,
  saved: DailyRunReport,
  fresh: boolean
) {
  const { day, destination } = saved;
  const common = { type: "daily_report", kind: "proxy", day, session, actor: `agent:${session}` };
  const result = { day, acts: saved.acts };
  const settle = async (
    state: "sent" | "local" | "unknown" | "destination_notice_pending",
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

  const records = await ledger.readDays();
  if (
    records.some(
      (row) =>
        row.type === "daily_report" && row.day === day && row.state === "destination_notice_pending"
    )
  ) {
    return { ...result, state: "destination_notice_pending", link: undefined };
  }
  const marker = `daily-report-${day}`;
  const initialKey = saved.key ?? dailyReportKey(destination, config.owner.email, marker);
  const attempts = reportAttempts(records, saved, initialKey);
  const attempt: Attempt = attempts.at(-1) ?? { key: initialKey, times: new Map() };
  const legacy = !fresh && attempts.length === 0 && typeof saved.session === "string";
  const senders = new Set(attempts.flatMap(({ times }) => [...times.keys()]));
  if (legacy && saved.session) senders.add(saved.session);
  const expired = [...attempt.times.values()].some(
    (at) => !Number.isFinite(at) || now.getTime() - at >= DAILY_REQUEST_KEY_TTL_MS
  );
  const moved = destination !== config.report_to;
  const queue = (failure: DailyFailure) => queueDailyFailure(ledger, session, now, failure);
  const unknown = async () => {
    const key = `daily-report-unknown:${destination}:${day}`;
    await queue({
      key,
      type: "dispatch_publication_unknown",
      state: "unknown",
      operation: "daily_report",
      message: `Delivery of the daily report for ${day} to ${destination} is unknown.`,
    });
    return settle("unknown", undefined, key);
  };
  const undeliverable = async () => {
    const key = `daily-report-destination:${destination}:${day}`;
    await queue({
      key,
      type: "destination_unavailable",
      operation: "daily_report",
      message: `The daily report for ${day} could not be delivered to ${destination}.\n\n${saved.body}`,
    });
    return settle("destination_notice_pending", undefined, key);
  };
  if (moved && !/^dispatch:\/\/[A-Z][A-Z0-9]*-\d+$/.test(destination)) return undeliverable();

  try {
    if (attempt.refusal) throw new DispatchCreateRefused(attempt.refusal);
    const transport = dailyReviewDispatch({ ...config, report_to: destination }, session);
    if (legacy || moved || expired || attempt.committed) {
      let receipt: { link: string } | undefined;
      try {
        receipt = await transport.readDailyReport(marker, saved.body, senders);
      } catch (error) {
        if (moved && unavailableDestination(error)) return undeliverable();
        if (expired) return unknown();
        throw error;
      }
      if (receipt) return settle("sent", receipt.link);
      if (attempt.committed) {
        if (expired) return unknown();
        throw new Error(`Cannot confirm the report on ${destination.slice("dispatch://".length)}`);
      }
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
    const receipt = await transport.postDailyReport(marker, key, saved.body, {
      senders,
      async beforePost() {
        if (!alreadyAttempted) await record("posting");
        senders.add(session);
      },
      async recordRefusal() {
        if (!alreadyAttempted) await record("post_refused");
      },
      async recordNativeRefusal(code) {
        await record("dispatch_refused", code);
      },
      async recordCommitted() {
        await record("post_committed");
      },
    });
    return settle("sent", receipt.link);
  } catch (error) {
    if (moved && unavailableDestination(error)) return undeliverable();
    throw error;
  }
}
