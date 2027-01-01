import { registerCommand } from "./cli.ts";
import { loadConfig, type ProxyConfig } from "./config.ts";
import { pendingDailyAskRefs } from "./daily-ask-wake.ts";
import { recordCoverActCommand } from "./daily-cover-record.ts";
import { type FeedbackInput, recordDailyFeedback } from "./daily-feedback.ts";
import { type DailyFeedbackCounts, dailyFeedbackCounts } from "./daily-inbox-feedback.ts";
import { reconcileModeHolds } from "./daily-mode-holds.ts";
import { DAILY_REQUEST_KEY_TTL_MS, DispatchPublicationUnconfirmed } from "./daily-publication.ts";
import { costByKind, renderDailyReport } from "./daily-report.ts";
import { deliverDailyReport } from "./daily-report-delivery.ts";
import { dailyReportKey, dailyReviewDispatch } from "./daily-review-dispatch.ts";
import { dailyReviewRepairDelivery } from "./daily-review-repair.ts";
import { renderDailyReview, selectDailyReview } from "./daily-review-selection.ts";
import { processReviewComment } from "./daily-review-worker.ts";
import {
  type DailyRunReview,
  dailyFeedbackRetryStarts,
  dailyReportStream,
  readDailyRunReports,
  saveDailyRunReport,
  saveDailyRunReview,
  withDailyReportDelivery,
  withDailyReviewDelivery,
} from "./daily-run-report-file.ts";
import {
  completedDailyReports,
  completedDailyReviews,
  type DailyWindow,
  dailyWindow,
  dueDailyReportWindows,
  dueDailyReviewWindows,
  scheduledDailyWakeWork,
  unfinishedDailyReviews,
} from "./daily-schedule.ts";
import { newEntry } from "./entry.ts";
import { stopIsCurrent } from "./judge-work.ts";
import { type Ledger, openLedger } from "./ledger.ts";
import { requireCurrentLedger } from "./lifecycle-location.ts";
import {
  assertReportDestination,
  isolatedReportOrigin,
  reportFilePath,
} from "./report-destination.ts";
import { queueFailureForWake } from "./report-wake-queue.ts";
import { appendRunReport, runReportPath } from "./run-report-file.ts";
import { registerWakeHooks } from "./wake-hooks.ts";

const REVIEW_ASK_UNATTRIBUTED =
  "Dispatch accepted the review ask, but its receipt could not be confirmed.";
const REVIEW_ASK_UNKNOWN = "Delivery of the review ask is unknown.";

async function dailyDestination(destination: string | undefined) {
  if (!destination || reportFilePath(destination)) return;
  try {
    assertReportDestination({ report_to: destination });
    return destination;
  } catch (error) {
    await appendRunReport({
      type: "destination_refused",
      destination,
      at: new Date().toISOString(),
      error: String(error),
    });
  }
}

export async function reconcileDailyFeedback(input: Omit<FeedbackInput, "delivery">) {
  const initial = await input.ledger.readDays();
  if (stopIsCurrent(initial)) return;
  const delivery = dailyReviewDispatch(input.config, input.session);
  const localOnly =
    !input.config.report_to ||
    Boolean(reportFilePath(input.config.report_to)) ||
    !isolatedReportOrigin();
  const reportFailure = async (key: string, type: string, message: string) => {
    const history = await input.ledger.readDays();
    if (history.some((entry) => entry.type === "report" && entry.failure_key === key)) return;
    const failure = { key, type, message, at: input.now.toISOString(), session: input.session };
    if (await queueFailureForWake(input.config, failure)) return;
    await appendRunReport(failure);
    await input.ledger.append(
      newEntry({
        type: "report",
        kind: "proxy",
        state: "local",
        failure_key: key,
        failure_type: type,
        session: input.session,
        actor: `agent:${input.session}`,
      })
    );
  };
  try {
    await recordDailyFeedback({ ...input, delivery });
  } catch (error) {
    await reportFailure(
      `daily-review-read:${input.now.toISOString().slice(0, 10)}`,
      "source_unreadable",
      `Daily review feedback could not be read: ${String(error)}`
    );
  }
  await reconcileModeHolds({
    ...input,
    delivery,
    localOnly,
    deliveryAt: (report_to) => dailyReviewDispatch({ ...input.config, report_to }, input.session),
    async reportFailure({ key, type, message, item }) {
      await queueFailureForWake(input.config, {
        key,
        type,
        message,
        item,
        session: input.session,
        at: input.now.toISOString(),
      });
    },
  });
}

interface DailyCommandContext {
  config: ProxyConfig;
  now: Date;
  window?: DailyWindow;
  ledger: Ledger;
  session?: string;
}

function dailyCommand(
  command: "review" | "report",
  args: string[],
  configPath?: string
): DailyCommandContext {
  if (args.length) throw new Error(`Usage: owner-proxy ${command} [--config <path>]`);
  const config = loadConfig(configPath);
  const now = new Date();
  const window = dailyWindow(now, config.review_at);
  const ledger = openLedger(requireCurrentLedger(config));
  const session =
    process.env.OMP_SESSION_ID ??
    process.env.ENVOY_SESSION_ID ??
    process.env.CLAUDE_CODE_SESSION_ID;
  return { config, now, window, ledger, session };
}

export async function dailyReviewCommand(args: string[], configPath?: string) {
  if (args[0] === "--entry" && args.length === 2 && args[1]) {
    const { config, now, ledger, session } = dailyCommand("review", [], configPath);
    if (!session) throw new Error("Review comment processing needs a worker session");
    const review = dailyReviewDispatch(config, session);
    return processReviewComment({
      id: args[1],
      config,
      now,
      ledger,
      session,
      delivery: dailyReviewRepairDelivery(config, review, ledger),
    });
  }
  const context = dailyCommand("review", args, configPath);
  return withDailyReviewDelivery(() => reviewDailyWindows(context));
}

async function reviewDailyWindows({ config, now, window, ledger, session }: DailyCommandContext) {
  const records = await ledger.readDays();
  if (stopIsCurrent(records)) return { stopped: true };
  const completed = completedDailyReviews(records);
  const existing = window && completed.get(window.day);
  const todayResult =
    window && existing
      ? {
          day: window.day,
          state: existing.state,
          document: existing.document,
          ask: existing.ask_link,
        }
      : undefined;
  const pending = await unfinishedDailyReviews(config, records, now);
  const savedByDay = new Map(pending.map((saved) => [saved.day, saved]));
  const days = dueDailyReviewWindows(config, records, now, pending);
  if (!days.length) return todayResult ?? { due: false };
  if (!session) throw new Error("The owner proxy has no parent session ID");

  const stream = dailyReportStream(config);
  const entryIds = new Set(records.map(({ id }) => id));
  const deliver = async ({ day, from, to }: DailyWindow, saved: DailyRunReview | undefined) => {
    const common = { type: "daily_review", kind: "proxy", day, session, actor: `agent:${session}` };
    if (!saved) {
      const selection = selectDailyReview(records, from, to, config.owner.email);
      if (!selection.sections.length) {
        await ledger.append(newEntry({ ...common, state: "empty" }), { ifRunning: true });
        return { day, state: "empty" };
      }
      const destination = (await dailyDestination(config.report_to)) ?? null;
      const identity = {
        stream,
        day,
        owner: config.owner.github,
        destination,
        to: to.toISOString(),
      };
      const body = await saveDailyRunReview(identity, entryIds, () =>
        renderDailyReview(selection, from, to, costByKind(records, from, to))
      );
      if (body === undefined) throw new Error(`Could not save the review for ${day}`);
      saved = { day, body, destination, to: identity.to };
    }

    const destination =
      saved.destination === undefined
        ? ((await dailyDestination(config.report_to)) ?? null)
        : saved.destination;
    if (destination === null) {
      const document = runReportPath();
      await ledger.append(newEntry({ ...common, state: "local", document }), { ifRunning: true });
      return { day, state: "local", document };
    }
    assertReportDestination({ report_to: destination });
    const delivery = dailyReviewDispatch({ ...config, report_to: destination }, session);
    const published = await delivery
      .publishReview(day, saved.body)
      .catch(async (error: unknown) => {
        if (!(error instanceof DispatchPublicationUnconfirmed)) throw error;
        const type =
          error.state === "unknown"
            ? "dispatch_publication_unknown"
            : "dispatch_committed_unattributed";
        const reason = `Delivery of the review document for ${day} could not be confirmed.`;
        await queueFailureForWake(config, {
          key: `owner-proxy:review-document:${error.requestKey}`,
          type,
          session,
          at: now.toISOString(),
          item: destination,
          message: reason,
        });
        await ledger.append(newEntry({ ...common, state: error.state, reason }), {
          ifRunning: true,
        });
        return { day, state: error.state };
      });
    if ("state" in published) return published;
    const priorDocument = records.findLast(
      (row) =>
        row.type === "daily_review" &&
        row.day === day &&
        row.state === "document_sent" &&
        row.document === published.document
    );
    const expiresAt =
      typeof priorDocument?.expires_at === "string"
        ? priorDocument.expires_at
        : new Date(now.getTime() + DAILY_REQUEST_KEY_TTL_MS).toISOString();
    if (stopIsCurrent(await ledger.readDays()))
      return { stopped: true, day, document: published.document };
    const publication = {
      ...common,
      ...published,
      entry_ids: [...new Set(Object.values(published.sections))],
      expires_at: expiresAt,
    };
    const documentReceipt =
      priorDocument ??
      (await ledger.append(newEntry({ ...publication, state: "document_sent" }), {
        ifRunning: true,
      }));
    let unconfirmed: "unknown" | "committed_unattributed" | undefined;
    const ask = await delivery.openReviewAsk({
      key: `daily-review-${day}`,
      question: `Read the [daily review](${published.document}). Comment on the sections that need a correction, then close this ask.`,
      async onCommittedUnattributed(requestKey) {
        unconfirmed = "committed_unattributed";
        await queueFailureForWake(config, {
          key: `owner-proxy:dispatch-committed-unattributed:daily-review-ask:${requestKey}`,
          type: "dispatch_committed_unattributed",
          session,
          at: now.toISOString(),
          item: published.document,
          message: `${REVIEW_ASK_UNATTRIBUTED} Review day ${day}.`,
        });
      },
      async onUnknown(requestKey) {
        unconfirmed = "unknown";
        await queueFailureForWake(config, {
          key: `owner-proxy:dispatch-unknown:daily-review-ask:${requestKey}`,
          type: "dispatch_publication_unknown",
          session,
          at: now.toISOString(),
          item: published.document,
          message: `${REVIEW_ASK_UNKNOWN} Review day ${day}.`,
        });
      },
    });
    if (!ask) {
      if (!unconfirmed) return { day, state: "pending", document: published.document };
      await ledger.append(
        newEntry({ ...publication, state: unconfirmed, document_receipt_id: documentReceipt.id }),
        { ifRunning: true }
      );
      return { day, state: unconfirmed, document: published.document };
    }
    await ledger.append(
      newEntry({
        ...publication,
        state: "sent",
        ask_id: ask.id,
        ask_link: ask.link,
        document_receipt_id: documentReceipt.id,
      })
    );
    return { day, state: "sent", document: published.document, ask: ask.link };
  };

  let lastDelivered: Awaited<ReturnType<typeof deliver>> | undefined;
  const failures: unknown[] = [];
  for (const due of days) {
    if (stopIsCurrent(await ledger.readDays())) return { stopped: true };
    try {
      const result = await deliver(due, savedByDay.get(due.day));
      if (result.stopped) return result;
      lastDelivered = result;
    } catch (error) {
      const reason = error instanceof Error ? error.message : String(error);
      const day = due.day;
      const previous = records.findLast((row) => row.type === "daily_review" && row.day === day);
      if (previous?.state !== "failed" || previous.reason !== reason) {
        await ledger.append(
          newEntry({
            type: "daily_review",
            kind: "proxy",
            day,
            state: "failed",
            reason,
            session,
            actor: `agent:${session}`,
          }),
          { ifRunning: true }
        );
      }
      failures.push(error);
    }
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length) {
    const messages = failures.map((error) =>
      error instanceof Error ? error.message : String(error)
    );
    throw new AggregateError(failures, messages.join("\n"));
  }
  return todayResult ?? lastDelivered ?? { due: false };
}

export async function dailyReportCommand(args: string[], configPath?: string) {
  const context = dailyCommand("report", args, configPath);
  return withDailyReportDelivery(() => reportDailyWindows(context));
}

async function reportDailyWindows({ config, now, ledger, session }: DailyCommandContext) {
  const day = now.toISOString().slice(0, 10);
  const records = await ledger.readDays();
  if (stopIsCurrent(records)) return { stopped: true };
  const stream = dailyReportStream(config);
  const fileReports = await readDailyRunReports(stream);
  const completed = completedDailyReports(records, config.report_to);
  const sent = completed.get(day);
  const result = sent && { day, state: sent.state, link: sent.link, acts: sent.acts };
  const reviews = await unfinishedDailyReviews(config, records, now).catch((error) => {
    console.error(`Could not read saved daily reviews: ${String(error)}`);
    return [];
  });
  const due = dueDailyReportWindows(config, records, now, fileReports, reviews);
  if (!session) {
    if (!due.length && !result) return { due: false };
    if (result) return result;
    throw new Error("The owner proxy has no parent session ID");
  }
  const prepare = async ({ day, from, to }: DailyWindow) => {
    const review = records.findLast((entry) => entry.type === "daily_review" && entry.day === day);
    const committed =
      review?.state === "committed_unattributed" ||
      records.some(
        (entry) =>
          entry.type === "report" &&
          entry.state === "committed_unattributed" &&
          entry.day === day &&
          entry.write_operation === "daily_review_ask"
      );
    const reviewWritten = review?.state === "sent" || review?.state === "local";
    const reviewExpected =
      review !== undefined ||
      reviews.some((saved) => saved.day === day) ||
      selectDailyReview(records, from, to, config.owner.email).sections.length > 0;
    const reviewStatus =
      reviewWritten || review?.state === "empty" || (!committed && !reviewExpected)
        ? undefined
        : committed
          ? {
              state: "failed" as const,
              reason: REVIEW_ASK_UNATTRIBUTED,
            }
          : review?.state === "unknown"
            ? { state: "failed" as const, reason: REVIEW_ASK_UNKNOWN }
            : review?.state === "failed" && typeof review.reason === "string"
              ? { state: "failed" as const, reason: review.reason }
              : { state: "pending" as const, reason: "The scheduled review has not finished." };
    const destination = await dailyDestination(config.report_to);
    const retryFrom = dailyFeedbackRetryStarts(fileReports);
    let feedbackCounts: DailyFeedbackCounts | undefined;
    try {
      feedbackCounts = await dailyFeedbackCounts(
        config,
        records,
        from,
        to,
        undefined,
        fileReports.flatMap((saved) => saved.feedback_event_ids ?? []),
        retryFrom
      );
    } catch {
      feedbackCounts = undefined;
    }
    if (!feedbackCounts || feedbackCounts.readableAskCount === 0) {
      const history = await ledger.readDays();
      if (stopIsCurrent(history)) return;
      const key = `daily-inbox-read:${day}`;
      if (!history.some((entry) => entry.type === "report" && entry.attempted_key === key)) {
        const failure = {
          key,
          type: "source_unreadable",
          message: "The daily report could not read scoped Inbox feedback from Dispatch.",
          at: now.toISOString(),
          session,
        };
        if (!(await queueFailureForWake(config, failure))) await appendRunReport(failure);
      }
    }
    const { body, acts, actKeys, correctionEntryIds } = await renderDailyReport({
      records,
      fileReports,
      config,
      from,
      to,
      feedbackCounts,
      reviewWritten,
      reviewStatus,
      allowCorrectionReply: destination !== undefined,
    });
    if (stopIsCurrent(await ledger.readDays())) return;
    const saved = await saveDailyRunReport({
      type: "daily_report",
      stream,
      day,
      at: new Date().toISOString(),
      acts,
      act_keys: actKeys,
      body,
      correction_entry_ids: correctionEntryIds,
      feedback_event_ids: feedbackCounts?.feedbackEventIds ?? [],
      feedback_retry_from: feedbackCounts ? (feedbackCounts.feedbackRetryFrom ?? {}) : retryFrom,
      ...(feedbackCounts && { feedback_retry_complete: true }),
      owner: config.owner.github,
      session,
      destination,
      key: destination && dailyReportKey(destination, config.owner.email, `daily-report-${day}`),
    });
    fileReports.push(saved);
    return saved;
  };
  let todayResult = result;
  const failures: unknown[] = [];
  for (const reportWindow of due) {
    if (stopIsCurrent(await ledger.readDays())) return { stopped: true };
    try {
      const existing = fileReports.find((entry) => entry.day === reportWindow.day);
      const saved = existing ?? (await prepare(reportWindow));
      if (!saved || stopIsCurrent(await ledger.readDays())) return { stopped: true };
      const delivered = await deliverDailyReport(
        { config, ledger, now, session },
        saved,
        !existing
      );
      if (saved.day === day) todayResult = delivered;
    } catch (error) {
      failures.push(
        reportWindow.day === day
          ? error
          : new Error(`Could not deliver the report for ${reportWindow.day}`, { cause: error })
      );
    }
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length) {
    const messages = failures.map((error) =>
      error instanceof Error ? error.message : String(error)
    );
    throw new AggregateError(failures, messages.join("\n"));
  }
  return todayResult ?? { due: false };
}

export function registerDailyCommands(): void {
  registerCommand("record-cover-act", recordCoverActCommand);
  registerCommand("report", dailyReportCommand);
  registerCommand("review", dailyReviewCommand);
  registerWakeHooks({
    async beforeWork(input, state) {
      await reconcileDailyFeedback(input);
      return state ? pendingDailyAskRefs(state) : [];
    },
    async learningWork(config, ledger, now) {
      return scheduledDailyWakeWork({ config, records: await ledger.readDays(), now });
    },
  });
}
