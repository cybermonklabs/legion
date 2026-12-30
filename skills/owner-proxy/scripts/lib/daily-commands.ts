import { registerCommand } from "./cli.ts";
import { loadConfig } from "./config.ts";
import { type FeedbackInput, recordDailyFeedback } from "./daily-feedback.ts";
import { dailyFeedbackCounts } from "./daily-inbox-feedback.ts";
import { reconcileModeHolds } from "./daily-mode-holds.ts";
import { costByKind, type FeedbackCounts, renderDailyReport } from "./daily-report.ts";
import { dailyReviewDispatch } from "./daily-review-dispatch.ts";
import { dailyReviewRepairDelivery } from "./daily-review-repair.ts";
import { renderDailyReview, selectDailyReview } from "./daily-review-selection.ts";
import { processReviewComment } from "./daily-review-worker.ts";
import { dailyWindow } from "./daily-schedule.ts";
import { newEntry } from "./entry.ts";
import { reportUsingLedger } from "./failure-report.ts";
import { stopIsCurrent } from "./judge-work.ts";
import { openLedger } from "./ledger.ts";
import { requireCurrentLedger } from "./lifecycle-location.ts";
import { assertReportDestination, isolatedReportOrigin } from "./report-destination.ts";
import {
  appendRunReport,
  readDailyRunReports,
  runReportPath,
  saveDailyRunReport,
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

function dailyCommand(command: "review" | "report", args: string[], configPath?: string) {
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
  const selection = selectDailyReview(records, from, to, config.owner.email);
  const delivery = dailyReviewDispatch(config, session, records);
  const common = { type: "daily_review", kind: "proxy", day, session, actor: `agent:${session}` };
  if (!selection.sections.length) {
    await ledger.append(newEntry({ ...common, state: "empty" }));
    return { day, state: "empty" };
  }
  const body = renderDailyReview(selection, from, to, costByKind(records, from, to));
  await appendRunReport({ type: "daily_review", day, owner: config.owner.github, body });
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
  const { config, now, window, ledger, session } = dailyCommand("report", args, configPath);
  if (!window) return { due: false };
  const { day, from, to } = window;
  const records = await ledger.readDays();
  if (stopIsCurrent(records)) return { stopped: true };
  const sent = records.findLast(
    (entry) =>
      entry.type === "daily_report" &&
      entry.day === day &&
      (entry.state === "sent" || entry.state === "local")
  );
  if (sent) return { day, state: sent.state, link: sent.link, acts: sent.acts };
  if (!session) throw new Error("The owner proxy has no parent session ID");
  const review = records.findLast((entry) => entry.type === "daily_review" && entry.day === day);
  if (!review) throw new Error("Run today's owner-proxy review before reporting it");
  const stream = JSON.stringify([config.path, config.owner.email.toLowerCase()]);
  const fileReports = await readDailyRunReports(stream);
  let report = fileReports.find((saved) => saved.day === day);
  if (!report) {
    const destination = await dailyDestination(config.report_to);
    let feedbackCounts: FeedbackCounts | undefined;
    try {
      feedbackCounts = await dailyFeedbackCounts(config, records, from, to);
    } catch {
      const history = await ledger.readDays();
      if (stopIsCurrent(history)) return { stopped: true };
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
    if (stopIsCurrent(await ledger.readDays())) return { stopped: true };
    report = await saveDailyRunReport({
      type: "daily_report",
      stream,
      day,
      at: new Date().toISOString(),
      acts,
      act_keys: actKeys,
      body,
      correction_entry_ids: correctionEntryIds,
      owner: config.owner.github,
      destination,
    });
  }
  if (stopIsCurrent(await ledger.readDays())) return { stopped: true };
  const destination = await dailyDestination(report.destination);
  const posted = destination
    ? await dailyReviewDispatch({ ...config, report_to: destination }, session, records).postReport(
        `daily-report-${day}`,
        report.body
      )
    : undefined;
  const state = posted ? "sent" : "local";
  const link = posted?.link ?? runReportPath();
  await ledger.append(
    newEntry({
      type: "daily_report",
      kind: "proxy",
      day,
      state,
      link,
      acts: report.acts,
      act_keys: report.act_keys,
      correction_entry_ids: report.correction_entry_ids,
      session,
      actor: `agent:${session}`,
    })
  );
  return { day, state, link, acts: report.acts };
}

export function registerDailyCommands() {
  registerCommand("report", dailyReportCommand);
  registerCommand("review", dailyReviewCommand);
}
