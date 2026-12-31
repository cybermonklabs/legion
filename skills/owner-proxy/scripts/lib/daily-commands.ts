import { registerCommand } from "./cli.ts";
import { loadConfig, type ProxyConfig } from "./config.ts";
import { type FeedbackInput, recordDailyFeedback } from "./daily-feedback.ts";
import { type DailyFeedbackCounts, dailyFeedbackCounts } from "./daily-inbox-feedback.ts";
import { reconcileModeHolds } from "./daily-mode-holds.ts";
import { costByKind, renderDailyReport } from "./daily-report.ts";
import { dailyReportKey, dailyReviewDispatch } from "./daily-review-dispatch.ts";
import { dailyReviewRepairDelivery } from "./daily-review-repair.ts";
import { renderDailyReview, selectDailyReview } from "./daily-review-selection.ts";
import { processReviewComment } from "./daily-review-worker.ts";
import {
  completedDailyReports,
  completedDailyReviews,
  type DailyWindow,
  dailyWindow,
  dueDailyReportWindows,
  unfinishedDailyReviews,
  windowForDay,
} from "./daily-schedule.ts";
import { DispatchCreateRefused } from "./dispatch-create-outcome.ts";
import { newEntry } from "./entry.ts";
import { reportUsingLedger } from "./failure-report.ts";
import { stopIsCurrent } from "./judge-work.ts";
import { type Ledger, openLedger } from "./ledger.ts";
import { requireCurrentLedger } from "./lifecycle-location.ts";
import { assertReportDestination, isolatedReportOrigin } from "./report-destination.ts";
import {
  appendRunReport,
  appendRunReportOnce,
  type DailyRunReport,
  type DailyRunReview,
  dailyReportStream,
  readDailyRunReports,
  runReportPath,
  saveDailyRunReport,
  saveDailyRunReview,
  withDailyReportDelivery,
  withDailyReviewDelivery,
} from "./run-report-file.ts";

async function dailyDestination(destination: string | undefined) {
  if (!destination) return;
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
  const localOnly = !input.config.report_to || !isolatedReportOrigin();
  const reportFailure = async (key: string, type: string, message: string) => {
    const history = await input.ledger.readDays();
    if (history.some((entry) => entry.type === "report" && entry.failure_key === key)) return;
    const failure = { key, type, message, at: input.now.toISOString(), session: input.session };
    if (!localOnly) {
      await reportUsingLedger(input.config, failure, input.session, input.ledger);
      return;
    }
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
  await reconcileModeHolds({ ...input, delivery, localOnly });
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
  const days = new Map<string, DailyRunReview | undefined>(
    pending.map((saved) => [saved.day, saved])
  );
  if (window && !existing && !days.has(window.day)) days.set(window.day, undefined);
  if (!days.size) return todayResult ?? { due: false };
  if (!session) throw new Error("The owner proxy has no parent session ID");

  const stream = dailyReportStream(config);
  const entryIds = new Set(records.map(({ id }) => id));
  const deliver = async (day: string, saved: DailyRunReview | undefined) => {
    const { from, to } = windowForDay(day, config.review_at);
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
    if (destination !== config.report_to) {
      throw new Error(
        `The saved review for ${day} requires its original destination ${destination}`
      );
    }
    assertReportDestination({ report_to: destination });
    const expiresAt = new Date(Date.parse(saved.to) + 86_400_000).toISOString();
    const delivery = dailyReviewDispatch(config, session);
    const published = await delivery.publishReview(day, saved.body);
    if (stopIsCurrent(await ledger.readDays()))
      return { stopped: true, day, document: published.document };
    const ask = await delivery.openReviewAsk({
      key: `daily-review-${day}`,
      question: `Read the [daily review](${published.document}). Comment on the sections that need a correction, then close this ask.`,
      async onCommittedUnattributed(requestKey) {
        const failureKey = `owner-proxy:dispatch-committed-unattributed:daily-review-ask:${requestKey}`;
        const previous = (await ledger.readDays()).find(
          (row) => row.type === "report" && row.failure_key === failureKey
        );
        const report =
          previous ??
          (await ledger.append(
            newEntry({
              ...common,
              type: "report",
              state: "committed_unattributed",
              failure_type: "dispatch_committed_unattributed",
              failure_key: failureKey,
              failure_item: published.document,
              write_operation: "daily_review_ask",
            })
          ));
        await appendRunReportOnce({ ...report, failure_key: failureKey });
      },
    });
    if (!ask) return { day, state: "pending", document: published.document };
    await ledger.append(
      newEntry({
        ...common,
        ...published,
        state: "sent",
        ask_id: ask.id,
        ask_link: ask.link,
        entry_ids: [...new Set(Object.values(published.sections))],
        expires_at: expiresAt,
      })
    );
    return { day, state: "sent", document: published.document, ask: ask.link };
  };

  let lastDelivered: Awaited<ReturnType<typeof deliver>> | undefined;
  const failures: unknown[] = [];
  for (const [day, saved] of days) {
    if (stopIsCurrent(await ledger.readDays())) return { stopped: true };
    try {
      const result = await deliver(day, saved);
      if (result.stopped) return result;
      lastDelivered = result;
    } catch (error) {
      const reason = error instanceof Error ? error.message : String(error);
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
  const completed = completedDailyReports(records);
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
    const committed = records.some(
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
              state: "pending" as const,
              reason: "Dispatch accepted the review ask, but its receipt could not be confirmed.",
            }
          : review?.state === "failed" && typeof review.reason === "string"
            ? { state: "failed" as const, reason: review.reason }
            : { state: "pending" as const, reason: "The scheduled review has not finished." };
    const destination = await dailyDestination(config.report_to);
    let feedbackCounts: DailyFeedbackCounts | undefined;
    try {
      const feedback = await dailyFeedbackCounts(
        config,
        records,
        from,
        to,
        undefined,
        fileReports.flatMap((saved) => saved.feedback_event_ids ?? [])
      );
      if (feedback.readableAskCount !== 0) feedbackCounts = feedback;
    } catch {
      feedbackCounts = undefined;
    }
    if (!feedbackCounts) {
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
        if (destination) await reportUsingLedger(config, failure, session, ledger);
        else await appendRunReport(failure);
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
      owner: config.owner.github,
      session,
      destination,
      key: destination && dailyReportKey(destination, config.owner.email, `daily-report-${day}`),
    });
    fileReports.push(saved);
    return saved;
  };
  const deliver = async (saved: DailyRunReport) => {
    const destination = await dailyDestination(
      saved.destination === config.report_to ? saved.destination : undefined
    );
    const common = {
      type: "daily_report",
      kind: "proxy",
      day: saved.day,
      session,
      actor: `agent:${session}`,
    };
    let posted: { link: string } | undefined;
    if (destination) {
      const attempts = new Map<string, number>();
      const markerKey = `daily-report-${saved.day}`;
      const key = saved.key ?? dailyReportKey(destination, config.owner.email, markerKey);
      let committed = false;
      for (const row of records) {
        if (
          row.type !== "daily_report" ||
          row.day !== saved.day ||
          row.destination !== destination ||
          (row.key !== undefined && row.key !== key)
        )
          continue;
        if (row.state === "dispatch_refused" && typeof row.refusal_code === "string") {
          throw new DispatchCreateRefused(row.refusal_code);
        }
        if (row.state === "posting") attempts.set(row.session, Date.parse(row.at));
        else if (row.state === "post_refused") attempts.delete(row.session);
        else if (row.state === "post_committed") committed = true;
      }
      const senders = new Set(attempts.keys());
      const firstAttempt = Math.min(...attempts.values());
      const alreadyAttempted = attempts.has(session);
      const recordPostingState = (
        state: "posting" | "post_refused" | "post_committed" | "dispatch_refused",
        refusalCode?: string
      ) =>
        ledger.append(
          newEntry({
            ...common,
            state,
            destination,
            key,
            ...(refusalCode && { refusal_code: refusalCode }),
            feedback_event_ids: saved.feedback_event_ids ?? [],
          }),
          { ifRunning: state === "posting" }
        );
      const transport = dailyReviewDispatch({ ...config, report_to: destination }, session);
      posted = await transport.postDailyReport(markerKey, key, saved.body, {
        senders,
        readBackOnly: committed || now.getTime() - firstAttempt >= 86_400_000,
        async beforePost() {
          if (!alreadyAttempted) await recordPostingState("posting");
          senders.add(session);
        },
        async recordRefusal() {
          if (!alreadyAttempted) await recordPostingState("post_refused");
        },
        async recordNativeRefusal(code) {
          await recordPostingState("dispatch_refused", code);
        },
        async recordCommitted() {
          await recordPostingState("post_committed");
        },
      });
    }
    const state = posted ? "sent" : "local";
    const link = posted?.link ?? runReportPath();
    await ledger.append(
      newEntry({
        ...common,
        state,
        link,
        acts: saved.acts,
        act_keys: saved.act_keys,
        correction_entry_ids: saved.correction_entry_ids,
        feedback_event_ids: saved.feedback_event_ids ?? [],
      })
    );
    return { day: saved.day, state, link, acts: saved.acts };
  };
  let todayResult = result;
  const failures: unknown[] = [];
  for (const reportWindow of due) {
    if (stopIsCurrent(await ledger.readDays())) return { stopped: true };
    try {
      const saved =
        fileReports.find((entry) => entry.day === reportWindow.day) ??
        (await prepare(reportWindow));
      if (!saved || stopIsCurrent(await ledger.readDays())) return { stopped: true };
      const delivered = await deliver(saved);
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

export function registerDailyCommands() {
  registerCommand("report", dailyReportCommand);
  registerCommand("review", dailyReviewCommand);
}
