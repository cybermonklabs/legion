import { registerCommand } from "./cli.ts";
import { loadConfig, type ProxyConfig } from "./config.ts";
import { type FeedbackInput, recordDailyFeedback } from "./daily-feedback.ts";
import { dailyFeedbackCounts } from "./daily-inbox-feedback.ts";
import { reconcileModeHolds } from "./daily-mode-holds.ts";
import { costByKind, type FeedbackCounts, renderDailyReport } from "./daily-report.ts";
import { dailyReviewDispatch } from "./daily-review-dispatch.ts";
import { dailyReviewRepairDelivery } from "./daily-review-repair.ts";
import { renderDailyReview, selectDailyReview } from "./daily-review-selection.ts";
import { processReviewComment } from "./daily-review-worker.ts";
import { completedDailyReports, type DailyWindow, dailyWindow } from "./daily-schedule.ts";
import { newEntry } from "./entry.ts";
import { reportUsingLedger } from "./failure-report.ts";
import { stopIsCurrent } from "./judge-work.ts";
import { type Ledger, openLedger } from "./ledger.ts";
import { requireCurrentLedger } from "./lifecycle-location.ts";
import { assertReportDestination, isolatedReportOrigin } from "./report-destination.ts";
import {
  appendRunReport,
  type DailyRunReport,
  dailyReportStream,
  readDailyRunReports,
  runReportPath,
  saveDailyRunReport,
  saveDailyRunReview,
  withDailyReportDelivery,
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
  const delivery = dailyReviewDispatch(input.config, input.session, initial);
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
    const records = await ledger.readDays();
    const review = dailyReviewDispatch(config, session, records);
    return processReviewComment({
      id: args[1],
      config,
      now,
      ledger,
      session,
      delivery: dailyReviewRepairDelivery(config, review, ledger),
    });
  }
  const { config, window, ledger, session } = dailyCommand("review", args, configPath);
  if (!window) return { due: false };
  const records = await ledger.readDays();
  if (stopIsCurrent(records)) return { stopped: true };
  const existing = records.findLast(
    (entry) => entry.type === "daily_review" && entry.day === window.day
  );
  if (existing)
    return {
      day: window.day,
      state: existing.state,
      document: existing.document,
      ask: existing.ask_link,
    };
  if (!session) throw new Error("The owner proxy has no parent session ID");
  const { day, from, to } = window;
  const delivery = dailyReviewDispatch(config, session, records);
  const common = { type: "daily_review", kind: "proxy", day, session, actor: `agent:${session}` };
  const body = await saveDailyRunReview(
    { stream: dailyReportStream(config), day, owner: config.owner.github },
    new Set(records.map(({ id }) => id)),
    () => {
      const selection = selectDailyReview(records, from, to, config.owner.email);
      if (!selection.sections.length) return;
      return renderDailyReview(selection, from, to, costByKind(records, from, to));
    }
  );
  if (body === undefined) {
    await ledger.append(newEntry({ ...common, state: "empty" }));
    return { day, state: "empty" };
  }
  if (!(await dailyDestination(config.report_to))) {
    const document = runReportPath();
    await ledger.append(newEntry({ ...common, state: "local", document }));
    return { day, state: "local", document };
  }
  const published = await delivery.publishReview(day, body);
  if (stopIsCurrent(await ledger.readDays()))
    return { stopped: true, day, document: published.document };
  const ask = await delivery.openAsk({
    key: `daily-review-${day}`,
    question: `Read the [daily review](${published.document}). Comment on the sections that need a correction, then close this ask.`,
  });
  await ledger.append(
    newEntry({
      ...common,
      ...published,
      state: "sent",
      ask_id: ask.id,
      ask_link: ask.link,
      entry_ids: [...new Set(Object.values(published.sections))],
      expires_at: new Date(to.getTime() + 86_400_000).toISOString(),
    })
  );
  return { day, state: "sent", document: published.document, ask: ask.link };
}

export async function dailyReportCommand(args: string[], configPath?: string) {
  const context = dailyCommand("report", args, configPath);
  return withDailyReportDelivery(() => reportDailyWindows(context));
}

async function reportDailyWindows({ config, now, ledger, session, window }: DailyCommandContext) {
  const day = now.toISOString().slice(0, 10);
  const records = await ledger.readDays();
  if (stopIsCurrent(records)) return { stopped: true };
  const stream = dailyReportStream(config);
  const fileReports = await readDailyRunReports(stream);
  const completed = completedDailyReports(records);
  const sent = window && completed.get(day);
  const result = sent && { day, state: sent.state, link: sent.link, acts: sent.acts };
  const earlier = fileReports
    .filter((saved) => saved.day < day && !completed.has(saved.day))
    .sort((left, right) => left.day.localeCompare(right.day));
  if (!session) {
    if (!window && !earlier.length) return { due: false };
    if (result) return result;
    throw new Error("The owner proxy has no parent session ID");
  }
  const prepareToday = async ({ from, to }: DailyWindow) => {
    const review = records.findLast((entry) => entry.type === "daily_review" && entry.day === day);
    if (!review) throw new Error("Run today's owner-proxy review before reporting it");
    const destination = await dailyDestination(config.report_to);
    let feedbackCounts: FeedbackCounts | undefined;
    try {
      feedbackCounts = await dailyFeedbackCounts(config, records, from, to);
    } catch {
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
      reviewWritten: review.state === "sent" || review.state === "local",
      allowCorrectionReply: destination !== undefined,
    });
    if (stopIsCurrent(await ledger.readDays())) return;
    return saveDailyRunReport({
      type: "daily_report",
      stream,
      day,
      at: new Date().toISOString(),
      acts,
      act_keys: actKeys,
      body,
      correction_entry_ids: correctionEntryIds,
      owner: config.owner.github,
      session,
      destination,
    });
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
      const senders = new Set(
        records
          .filter(
            (row) =>
              row.type === "daily_report" &&
              row.day === saved.day &&
              row.state === "posting" &&
              row.destination === destination
          )
          .map((row) => row.session)
      );
      if (saved.session) senders.add(saved.session);
      posted = await dailyReviewDispatch(
        { ...config, report_to: destination },
        session,
        records
      ).postReport(`daily-report-${saved.day}`, saved.body, {
        senders,
        async beforePost() {
          await ledger.append(newEntry({ ...common, state: "posting", destination }), {
            ifRunning: true,
          });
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
      })
    );
    return { day: saved.day, state, link, acts: saved.acts };
  };
  let earlierFailure: Error | undefined;
  for (const saved of earlier) {
    if (stopIsCurrent(await ledger.readDays())) return { stopped: true };
    try {
      await deliver(saved);
    } catch (error) {
      earlierFailure ??= new Error(`Could not deliver the report for ${saved.day}`, {
        cause: error,
      });
    }
  }
  let todayResult = result;
  try {
    if (window && !todayResult) {
      const saved = fileReports.find((entry) => entry.day === day) ?? (await prepareToday(window));
      if (!saved || stopIsCurrent(await ledger.readDays())) return { stopped: true };
      todayResult = await deliver(saved);
    }
  } catch (error) {
    if (!earlierFailure) throw error;
    const message = error instanceof Error ? error.message : String(error);
    throw new AggregateError([earlierFailure, error], `${earlierFailure.message}. ${message}`);
  }
  if (earlierFailure) throw earlierFailure;
  return todayResult ?? { due: false };
}

export function registerDailyCommands() {
  registerCommand("report", dailyReportCommand);
  registerCommand("review", dailyReviewCommand);
}
