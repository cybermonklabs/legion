import { KINDS, type ProxyConfig } from "./config.ts";
import { scopedOverturns } from "./daily-overturns.ts";
import { newEntry } from "./entry.ts";
import { stopIsCurrent } from "./judge-work.ts";
import type { Ledger } from "./ledger.ts";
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
  }): Promise<{ id: string; link: string }>;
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
}: ModeHoldInput) {
  const records = await ledger.readDays();
  const at = now.toISOString();
  if (stopIsCurrent(records)) return;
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
      const key = `mode-hold-${hold.id}`;
      const savedAsk = history.find(
        (entry) => entry.type === "mode_hold_ask" && entry.hold_id === hold.id
      );
      const message = `The proxy moved ${kind} to shadow ${location} after you overturned two acts within seven days.`;
      if (localOnly && !savedAsk) {
        if (
          !history.some((entry) => entry.type === "mode_hold_notice" && entry.hold_id === hold.id)
        ) {
          await appendRunReport({ type: "mode_hold_notice", at, hold_id: hold.id, body: message });
          await append("mode_hold_notice", {
            hold_id: hold.id,
            state: "local",
            link: runReportPath(),
          });
        }
        continue;
      }
      let ask: { id: string; link: string };
      if (typeof savedAsk?.ask_id === "string" && typeof savedAsk.ask_link === "string") {
        ask = { id: savedAsk.ask_id, link: savedAsk.ask_link };
      } else {
        if (stopIsCurrent(await ledger.readDays())) return;
        ask = await delivery.openAsk({
          key,
          question: `${message}\n\nShould the proxy resume decide for ${kind} ${location}?`,
          options: [RESUME, KEEP_SHADOW],
        });
        await append("mode_hold_ask", { hold_id: hold.id, ask_id: ask.id, ask_link: ask.link });
      }
      if (
        !localOnly &&
        config.report_to &&
        !history.some(
          (entry) =>
            entry.type === "mode_hold_notice" &&
            entry.hold_id === hold.id &&
            entry.state !== "local"
        )
      ) {
        if (stopIsCurrent(await ledger.readDays())) return;
        const notice = await delivery.postReport(
          key,
          `${message}\n\n[Answer the mode hold ask](${ask.link}).`
        );
        await append("mode_hold_notice", { hold_id: hold.id, link: notice.link });
      }
      const answer = await delivery.readAsk(ask.id);
      if (
        !answer ||
        answer.token !== undefined ||
        answer.by.toLowerCase() !== config.owner.email.toLowerCase() ||
        answer.selected.length !== 1 ||
        answer.selected[0] !== RESUME
      )
        continue;
      const answeredAt = Date.parse(answer.answeredAt);
      if (!(answeredAt >= Date.parse(savedAsk?.at ?? at) && answeredAt <= now.getTime())) continue;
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
