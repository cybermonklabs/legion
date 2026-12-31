import {
  captureCommand,
  captureKeyedDispatchCreate,
  type DispatchGet,
  dispatchApiAnswer,
  dispatchCreateKey,
} from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import type { ModeHoldAnswer } from "./daily-mode-holds.ts";
import { type ReviewComment, readReviewComments } from "./daily-review-comments.ts";
import {
  DispatchCreateRefused,
  DispatchPublicationUnconfirmed,
  decodeDispatchCreateOutcome,
} from "./dispatch-create-outcome.ts";
import { asObject, field } from "./json.ts";
import { readDocumentText } from "./record-doc.ts";
import { assertReportDestination, isolatedReportOrigin } from "./report-destination.ts";
import { type DailyPublicationJournal, withDailyPublicationDelivery } from "./run-report-file.ts";

export type { ReviewComment } from "./daily-review-comments.ts";
export const DAILY_PROXY_ASK_PREFIX = "Owner proxy daily review and mode notice";
export const DAILY_REQUEST_KEY_TTL_MS = 86_400_000;

function requestExpired(journal: DailyPublicationJournal) {
  const at = journal.firstAttemptAt;
  return at !== undefined && (at === null || Date.now() - at >= DAILY_REQUEST_KEY_TTL_MS);
}

export class DailyDispatchReadError extends Error {
  constructor(
    path: string,
    readonly status: number
  ) {
    super(`Dispatch ${path} did not succeed (status ${status})`);
  }
}

export function matchingDailyAsk(
  row: unknown,
  key: string,
  recipient: string,
  senders: ReadonlySet<string>
): string | undefined {
  const ask = asObject(row);
  const sender = ownNameWriter(row);
  if (
    typeof ask?.id === "string" &&
    sender !== undefined &&
    senders.has(sender) &&
    typeof ask.asked_of === "string" &&
    ask.asked_of.toLowerCase() === recipient &&
    typeof ask.question === "string" &&
    ask.question.split(/\r?\n/).includes(`<!-- owner-proxy:${key} -->`)
  )
    return ask.id;
}

function ownNameWriter(row: unknown): string | undefined {
  const author = asObject(field(row, "author"));
  const act = asObject(author?.act);
  const sender =
    author?.kind === "session" ? author.id : act?.session_proven === true ? act.session : undefined;
  if (
    typeof sender === "string" &&
    (act?.token_id == null || act.token_id === "") &&
    (act?.token_name == null || act.token_name === "")
  )
    return sender;
}

export function dailyReportKey(destination: string, owner: string, key: string) {
  return dispatchCreateKey(
    "daily-report",
    destination.slice("dispatch://".length),
    owner.toLowerCase(),
    key
  );
}

async function dispatch(path: string) {
  const result = await captureCommand(["dispatch", "api", "--path", path], { timeoutMs: 30_000 });
  const error = (result.stderr || result.stdout).trim();
  if (result.code === 1 && /^(?:ARTIFACT_NOT_FOUND|ISSUE_NOT_FOUND):/.test(error)) {
    return { status: 404, body: { error } };
  }
  return dispatchApiAnswer(result.code, result.stdout, result.stderr);
}

async function create(
  path: string,
  key: string,
  body: Record<string, unknown>,
  journal: DailyPublicationJournal,
  sender?: string
) {
  const forgetUnsentAttempt =
    sender === undefined ? undefined : await journal.recordAttempt(sender);
  const result = await captureKeyedDispatchCreate(path, key, body, {
    timeoutMs: 30_000,
    keyedOutcome: true,
  });
  if (result.dispatchRefusal || result.dispatchPostOmitted) {
    await forgetUnsentAttempt?.();
    throw new Error(
      result.dispatchRefusal?.reason ?? "Dispatch publication omitted by the wake limit"
    );
  }
  const outcome = decodeDispatchCreateOutcome(result);
  switch (outcome.status) {
    case "created":
    case "replayed":
      await journal.recordCommitted();
      return outcome.receipt;
    case "committed_no_receipt":
      await journal.recordCommitted();
      return;
    case "refused":
      await journal.recordRefusal(outcome.code, forgetUnsentAttempt ? sender : undefined);
      throw new DispatchCreateRefused(outcome.code);
    case "in_flight":
    case "uncertain":
      return;
  }
}

export async function getDailyDispatch(path: string) {
  const result = await dispatch(path);
  if (result.status !== 200) throw new DailyDispatchReadError(path, result.status);
  return result.body;
}

export function dailyReviewDispatch(config: ProxyConfig, session: string) {
  const issue = /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)$/.exec(config.report_to ?? "")?.[1];
  if (config.report_to && !issue)
    throw new Error("Daily reports need report_to to name a Dispatch issue");
  const ownerPath = issue && `/api/v1/issues/${issue}`;
  const base = issue && `dispatch://${issue}`;

  async function artifact(name: string, markdown: string) {
    if (!ownerPath || !base || !issue) throw new Error("Daily review delivery requires report_to");
    assertReportDestination(config);
    const slug = name.replace(/\./g, "-");
    const path = `${ownerPath}/artifacts/${slug}`;
    const key = dispatchCreateKey(
      "daily-review-document",
      base,
      config.owner.email.toLowerCase(),
      name
    );
    return withDailyPublicationDelivery(
      JSON.stringify([isolatedReportOrigin(), key]),
      async (journal) => {
        let meta = await dispatch(path);
        if (
          meta.status !== 200 &&
          !String(field(meta.body, "error")).startsWith("ARTIFACT_NOT_FOUND:")
        ) {
          throw new Error(`Cannot read ${base}/artifact/${slug}`);
        }
        if (meta.status !== 200 && !journal.committed) {
          await create(`${ownerPath}/artifacts`, key, { name, content: markdown }, journal);
          meta = await dispatch(path);
        }
        const id = field(meta.body, "id");
        if (meta.status !== 200 || typeof id !== "string")
          throw new Error(`Cannot confirm ${base}/artifact/${slug}`);
        return { id, link: `${base}/artifact/${slug}` };
      }
    );
  }

  async function createAsk({
    key,
    question,
    options,
    onCommittedUnattributed,
    onUnknown,
  }: {
    key: string;
    question: string;
    options?: readonly string[];
    onCommittedUnattributed?: (requestKey: string) => Promise<void>;
    onUnknown?: (requestKey: string) => Promise<void>;
  }) {
    if (!ownerPath || !base) throw new Error("Daily review asks require report_to");
    assertReportDestination(config);
    const target = { path: `${ownerPath}/asks`, link: base };
    const marker = `<!-- owner-proxy:${key} -->`;
    const body = `${DAILY_PROXY_ASK_PREFIX}\n\n${question}\n\n${marker}`;
    const recipient = config.owner.email.toLowerCase();
    const identity = JSON.stringify([isolatedReportOrigin(), base, recipient, key]);
    const requestKey = dispatchCreateKey("daily-ask", base, recipient, key);
    const readCurrent = async (journal: DailyPublicationJournal) => {
      if (!journal.senders.size) return;
      try {
        const rows = await getDailyDispatch(target.path);
        if (!Array.isArray(rows)) throw new Error("Dispatch returned no review ask list");
        for (const row of rows) {
          const id = matchingDailyAsk(row, key, recipient, journal.senders);
          if (id) return id;
        }
      } catch (error) {
        const canReport =
          (journal.committed && onCommittedUnattributed) ||
          ((journal.unknown || requestExpired(journal)) && onUnknown);
        if (!canReport) throw error;
      }
    };
    return withDailyPublicationDelivery(identity, async (journal) => {
      let id = await readCurrent(journal);
      if (!id && !journal.committed && !journal.unknown && !requestExpired(journal)) {
        const receipt = await create(
          target.path,
          requestKey,
          {
            question: body,
            asked_of: recipient,
            ...(options && { options: options.map((label) => ({ label })) }),
          },
          journal,
          session
        );
        id =
          matchingDailyAsk(receipt, key, recipient, journal.senders) ??
          (await readCurrent(journal));
      }
      if (!id) {
        if (journal.committed && onCommittedUnattributed) {
          await onCommittedUnattributed(requestKey);
          return;
        }
        if (journal.unknown || requestExpired(journal)) {
          await journal.recordUnknown();
          if (onUnknown) {
            await onUnknown(requestKey);
            return;
          }
        }
        throw new Error(`Cannot confirm daily proxy ask ${key}`);
      }
      return { id, link: `${target.link}/ask/${id}` };
    });
  }

  async function readDailyReport(
    markerKey: string,
    body: string | undefined,
    senders: ReadonlySet<string>
  ) {
    if (!issue) throw new Error("Daily report delivery requires report_to");
    assertReportDestination(config);
    const rows = await getDailyDispatch(`/api/v1/issues/${issue}/comments`);
    if (!Array.isArray(rows)) throw new Error(`Dispatch returned no comments list for ${issue}`);
    const marker = `<!-- owner-proxy:${markerKey} -->`;
    for (const row of rows) {
      const text = field(row, "body");
      if (typeof text !== "string")
        throw new Error(`Dispatch returned an incomplete comment on ${issue}`);
      const matches =
        body === undefined ? text.split(/\r?\n/).includes(marker) : text === `${body}\n\n${marker}`;
      if (!matches || !senders.has(ownNameWriter(row) ?? "")) continue;
      const id = field(row, "id");
      if (typeof id !== "string") throw new Error(`A report on ${issue} has no receipt`);
      return { link: `${base}/comment/${id}` };
    }
  }

  return {
    async publishReview(day: string, markdown: string) {
      const { id, link } = await artifact(`owner-proxy-review-${day}.md`, markdown);
      const doc = await readDocumentText(dispatch as DispatchGet, id, link);
      const text = Buffer.from(doc.markdown);
      const sections: Record<string, string> = {};
      let active: string | undefined;
      for (const block of doc.blocks) {
        if (block.type === "heading") {
          active = /^## Review ([0-7][0-9A-HJKMNP-TV-Z]{25})$/.exec(
            text.subarray(block.from, block.to).toString().trim()
          )?.[1];
        }
        if (active) sections[block.id] = active;
      }
      if (Object.keys(sections).length === 0)
        throw new Error(`No review sections read back from ${link}`);
      return { document: link, sections };
    },
    openReviewAsk: createAsk,
    openAsk: createAsk,
    async readAsk(id: string): Promise<ModeHoldAnswer | undefined> {
      const response = await getDailyDispatch(`/api/v1/asks/${encodeURIComponent(id)}`);
      const answer = asObject(field(field(response, "ask"), "answer"));
      if (
        !answer ||
        typeof answer.user !== "string" ||
        typeof answer.at !== "string" ||
        !Array.isArray(answer.selected) ||
        !answer.selected.every((value) => typeof value === "string")
      )
        return;
      return {
        id: typeof answer.id === "string" ? answer.id : `${id}:${answer.at}`,
        by: answer.user,
        ...(answer.act != null && { token: "delegated" }),
        answeredAt: answer.at,
        selected: answer.selected,
        link: `dispatch://ask/${id}`,
      };
    },
    readComments(document: string): Promise<ReviewComment[]> {
      return readReviewComments(document, getDailyDispatch);
    },
    readDailyReport,
    async postDailyReport(
      markerKey: string,
      requestKey: string,
      body: string,
      delivery: {
        senders: ReadonlySet<string>;
        beforePost(): Promise<void>;
        recordRefusal(): Promise<void>;
        recordCommitted(): Promise<void>;
        recordNativeRefusal(code: string): Promise<void>;
      }
    ) {
      if (!issue) throw new Error("Daily report delivery requires report_to");
      assertReportDestination(config);
      const path = `/api/v1/issues/${issue}/comments`;
      const marker = `<!-- owner-proxy:${markerKey} -->`;
      const text = `${body}\n\n${marker}`;
      await delivery.beforePost();
      const result = await captureKeyedDispatchCreate(
        path,
        requestKey,
        { body: text, mentions: [{ target: `person:${config.owner.email}` }] },
        { timeoutMs: 30_000, keyedOutcome: true }
      );
      if (result.dispatchRefusal || result.dispatchPostOmitted) {
        await delivery.recordRefusal();
        throw new Error(
          result.dispatchRefusal?.reason ?? "Dispatch publication omitted by the wake limit"
        );
      }
      const outcome = decodeDispatchCreateOutcome(result);
      if (outcome.status === "refused") {
        await delivery.recordNativeRefusal(outcome.code);
        throw new DispatchCreateRefused(outcome.code);
      }
      if (outcome.status === "created" || outcome.status === "replayed") {
        const id = field(outcome.receipt, "id");
        if (typeof id === "string") return { link: `${base}/comment/${id}` };
      }
      if (outcome.status !== "uncertain" && outcome.status !== "in_flight") {
        await delivery.recordCommitted();
        const readback = await readDailyReport(markerKey, body, delivery.senders);
        if (readback) return readback;
      }
      throw new Error(`Cannot confirm the report on ${issue}`);
    },
    async postReport(key: string, body: string) {
      if (!issue || !base) throw new Error("Daily report delivery requires report_to");
      assertReportDestination(config);
      const path = `/api/v1/issues/${issue}/comments`;
      const marker = `<!-- owner-proxy:${key} -->`;
      const requestKey = (generation: number) =>
        dailyReportKey(base, config.owner.email, generation ? `${key}:${generation}` : key);
      return withDailyPublicationDelivery(
        JSON.stringify([isolatedReportOrigin(), requestKey(0)]),
        async (journal) => {
          const unconfirmed = async () => {
            if (!journal.committed) await journal.recordUnknown();
            throw new DispatchPublicationUnconfirmed(
              journal.committed ? "committed_unattributed" : "unknown",
              requestKey(journal.generation)
            );
          };
          const readCurrent = async () => {
            if (!journal.senders.size) return;
            try {
              return await readDailyReport(key, undefined, journal.senders);
            } catch (error) {
              if (journal.committed || journal.unknown || requestExpired(journal))
                return unconfirmed();
              throw error;
            }
          };
          let readback = await readCurrent();
          if (readback) return readback;
          if (journal.committed || journal.unknown) return unconfirmed();
          if (requestExpired(journal)) await journal.renewAfterAbsence();
          const receipt = await create(
            path,
            requestKey(journal.generation),
            {
              body: `${body}\n\n${marker}`,
              mentions: [{ target: `person:${config.owner.email}` }],
            },
            journal,
            session
          );
          const id = field(receipt, "id");
          if (typeof id === "string") return { link: `${base}/comment/${id}` };
          readback = await readCurrent();
          if (readback) return readback;
          if (journal.committed) return unconfirmed();
          throw new Error(`Cannot confirm the report on ${issue}`);
        }
      );
    },
  };
}
