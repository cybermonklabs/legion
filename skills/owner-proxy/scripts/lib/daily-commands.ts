import { registerCommand } from "./cli.ts";
import { loadConfig } from "./config.ts";
import { type FeedbackInput, recordDailyFeedback } from "./daily-feedback.ts";
import { dailyFeedbackCounts } from "./daily-inbox-feedback.ts";
import { reconcileModeHolds } from "./daily-mode-holds.ts";
import { costByKind, renderDailyReport } from "./daily-report.ts";
import { dailyReviewDispatch } from "./daily-review-dispatch.ts";
import { dailyReviewRepairDelivery, repairDailyReviewAct } from "./daily-review-repair.ts";
import { renderDailyReview, selectDailyReview } from "./daily-review-selection.ts";
import { dailyWindow } from "./daily-schedule.ts";
import { newEntry } from "./entry.ts";
import { reportUsingLedger } from "./failure-report.ts";
import { stopIsCurrent } from "./judge-work.ts";
import { openLedger } from "./ledger.ts";

export async function reconcileDailyFeedback(input: Omit<FeedbackInput, "delivery">) {
  const initial = await input.ledger.readDays();
  if (stopIsCurrent(initial)) return;
  const delivery = dailyReviewDispatch(input.config, input.session, initial);
  const reportFailure = async (key: string, type: string, message: string) => {
    const history = await input.ledger.readDays();
    if (history.some((entry) => entry.type === "report" && entry.failure_key === key)) return;
    await reportUsingLedger(
      input.config,
      {
        key,
        type,
        message,
        at: new Date().toISOString(),
        session: input.session,
      },
      input.session,
      input.ledger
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
  await reconcileModeHolds({ ...input, delivery });
  const records = await input.ledger.readDays();
  const repairDelivery = dailyReviewRepairDelivery(input.config, delivery);
  for (const correction of records) {
    if (
      correction.type !== "owner_answer" ||
      correction.source !== "daily_review" ||
      correction.feedback !== "disagree" ||
      records.some(
        (entry) => entry.type === "review_repaired" && entry.correction_id === correction.id
      )
    )
      continue;
    const original = records.find(
      (entry) => entry.id === correction.corrects && entry.type === "confirmed"
    );
    if (!original) continue;
    const result = await repairDailyReviewAct(
      input.config,
      original,
      correction,
      input.ledger,
      repairDelivery
    );
    if (result.state === "unknown") {
      await reportFailure(
        `daily-review-repair:${correction.id}`,
        "write_unknown",
        `The repair of ${original.item} could not be confirmed: ${result.reason}`
      );
    } else if (result.state === "confirmed") {
      await input.ledger.append(
        newEntry({
          type: "review_repaired",
          kind: original.kind,
          correction_id: correction.id,
          entry_id: original.id,
          repair: result.repair,
          notice: result.notice,
          session: input.session,
          actor: `agent:${input.session}`,
        })
      );
    }
  }
}

function dailyCommand(command: "review" | "report", args: string[], configPath?: string) {
  if (args.length) throw new Error(`Usage: owner-proxy ${command} [--config <path>]`);
  const config = loadConfig(configPath);
  const now = new Date();
  const window = dailyWindow(now, config.review_at);
  const ledger = openLedger(config.ledger);
  const session =
    process.env.OMP_SESSION_ID ??
    process.env.ENVOY_SESSION_ID ??
    process.env.CLAUDE_CODE_SESSION_ID;
  return { config, now, window, ledger, session };
}

export async function dailyReviewCommand(args: string[], configPath?: string) {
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
  const published = await delivery.publishReview(
    day,
    renderDailyReview(selection, from, to, costByKind(records, from, to))
  );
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
  const { config, window, ledger, session } = dailyCommand("report", args, configPath);
  if (!window) return { due: false };
  const { day, from, to } = window;
  const records = await ledger.readDays();
  if (stopIsCurrent(records)) return { stopped: true };
  const sent = records.find(
    (entry) => entry.type === "daily_report" && entry.day === day && entry.state === "sent"
  );
  if (sent) return { day, state: "sent", link: sent.link, acts: sent.acts };
  if (!session) throw new Error("The owner proxy has no parent session ID");
  const review = records.findLast((entry) => entry.type === "daily_review" && entry.day === day);
  if (!review) throw new Error("Run today's owner-proxy review before reporting it");
  const { body, acts } = await renderDailyReport({
    records,
    config,
    from,
    to,
    feedbackCounts: await dailyFeedbackCounts(config, records, from, to).catch(() => undefined),
    reviewWritten: review.state === "sent",
  });
  if (stopIsCurrent(await ledger.readDays())) return { stopped: true };
  const { link, askId } = await dailyReviewDispatch(config, session, records).postReport(
    `daily-report-${day}`,
    body
  );
  await ledger.append(
    newEntry({
      type: "daily_report",
      kind: "proxy",
      day,
      state: "sent",
      link,
      ask_id: askId,
      acts,
      session,
      actor: `agent:${session}`,
    })
  );
  return { day, state: "sent", link, acts };
}

export function registerDailyCommands() {
  registerCommand("report", dailyReportCommand);
  registerCommand("review", dailyReviewCommand);
}
