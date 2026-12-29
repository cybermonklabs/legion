import { isDeepStrictEqual } from "node:util";
import { KINDS, type Kind, type ProxyConfig } from "./config.ts";
import { matchesConfirmedAnswer } from "./daily-answer-feedback.ts";
import { actTime } from "./daily-report.ts";
import { newEntry, type ProxyEntry, registerEntryType } from "./entry.ts";
import { asObject } from "./json.ts";
import type { Ledger } from "./ledger.ts";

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
}

const WEEK = 7 * 24 * 60 * 60_000;
const RESUME = "Resume decide";
const KEEP_SHADOW = "Keep shadow";

registerEntryType("mode_hold_ask", () => undefined);
registerEntryType("mode_hold_notice", () => undefined);

function overturns(
  records: readonly ProxyEntry[],
  kind: Kind,
  owner: string,
  now: number,
  after: number,
  usedActIds: ReadonlySet<unknown>
) {
  const acts = new Map(
    records
      .filter(
        (entry) => entry.kind === kind && entry.mode === "decide" && entry.type === "confirmed"
      )
      .map((entry) => [entry.id, entry])
  );
  const seen = new Set<string>();
  const pairs: Array<{ act: ProxyEntry; answer: ProxyEntry; time: number }> = [];
  for (const answer of records) {
    if (
      answer.type !== "owner_answer" ||
      answer.kind !== kind ||
      answer.feedback !== "disagree" ||
      answer.trigger !== "correction" ||
      answer.actor.toLowerCase() !== `person:${owner.toLowerCase()}` ||
      typeof answer.corrects !== "string" ||
      usedActIds.has(answer.corrects) ||
      typeof answer.answered_at !== "string"
    )
      continue;
    const act = acts.get(answer.corrects);
    if (
      !act ||
      act.item !== answer.item ||
      act.project !== answer.project ||
      seen.has(act.id) ||
      !isDeepStrictEqual(act.revision, answer.revision)
    )
      continue;
    if (answer.source === "dispatch") {
      const previous = asObject(answer.previous_answer);
      if (!previous || !matchesConfirmedAnswer(act, previous)) continue;
    }
    const at = Date.parse(answer.answered_at);
    if (
      !Number.isFinite(at) ||
      at < now - WEEK ||
      at > now ||
      at <= after ||
      at < Date.parse(actTime(act))
    )
      continue;
    seen.add(act.id);
    pairs.push({ act, answer, time: at });
  }
  return pairs.sort((a, b) => a.time - b.time || a.act.id.localeCompare(b.act.id));
}

export async function reconcileModeHolds({
  config,
  ledger,
  now,
  session,
  delivery,
}: ModeHoldInput) {
  const records = await ledger.readDays();
  const at = now.toISOString();
  const append = (kind: Kind, type: string, fields: Record<string, unknown>) =>
    ledger.append(newEntry({ ...fields, kind, type, at, session, actor: `agent:${session}` }));
  for (const kind of KINDS) {
    const history = records.filter(
      (record) => record.kind === kind && record.project === undefined
    );
    const latest = history.findLast(
      (entry) => entry.type === "mode_hold" || entry.type === "mode_hold_cleared"
    );
    const used = new Set(
      history
        .filter((entry) => entry.type === "mode_hold")
        .flatMap((entry) => (Array.isArray(entry.overturn_ids) ? entry.overturn_ids : []))
    );
    let hold = latest?.type === "mode_hold" ? latest : undefined;
    if (!hold) {
      const corrections = overturns(
        records,
        kind,
        config.owner.email,
        now.getTime(),
        latest ? Date.parse(latest.at) : -Infinity,
        used
      );
      if (corrections.length < 2) continue;
      hold = await append(kind, "mode_hold", {
        scope: "owner",
        state: "shadow",
        overturn_ids: corrections.slice(0, 2).map(({ act }) => act.id),
        correction_ids: corrections.slice(0, 2).map(({ answer }) => answer.id),
      });
    }
    const key = `mode-hold-${hold.id}`;
    const savedAsk = history.find(
      (entry) => entry.type === "mode_hold_ask" && entry.hold_id === hold.id
    );
    const message = `The proxy moved ${kind} to shadow across your projects after you overturned two acts within seven days.`;
    let ask: { id: string; link: string };
    if (typeof savedAsk?.ask_id === "string" && typeof savedAsk.ask_link === "string") {
      ask = { id: savedAsk.ask_id, link: savedAsk.ask_link };
    } else {
      ask = await delivery.openAsk({
        key,
        question: `${message}\n\nShould the proxy resume decide for ${kind}?`,
        options: [RESUME, KEEP_SHADOW],
      });
      await append(kind, "mode_hold_ask", { hold_id: hold.id, ask_id: ask.id, ask_link: ask.link });
    }
    if (
      config.report_to &&
      !history.some((entry) => entry.type === "mode_hold_notice" && entry.hold_id === hold.id)
    ) {
      const notice = await delivery.postReport(
        key,
        `${message}\n\n[Answer the mode hold ask](${ask.link}).`
      );
      await append(kind, "mode_hold_notice", { hold_id: hold.id, link: notice.link });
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
    await append(kind, "mode_hold_cleared", {
      scope: "owner",
      hold_id: hold.id,
      ask_id: ask.id,
      answer_id: answer.id,
      answer_link: ask.link,
      answered_at: answer.answeredAt,
    });
  }
}
