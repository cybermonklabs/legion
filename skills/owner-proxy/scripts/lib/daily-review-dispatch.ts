import {
  captureCommand,
  captureKeyedDispatchCreate,
  dispatchApiAnswer,
  dispatchCreateKey,
} from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import type { ModeHoldAnswer } from "./daily-mode-holds.ts";
import {
  DAILY_ISSUE_DESTINATION,
  DailyPublicationReceiptError,
  DispatchPublicationUnconfirmed,
  dailyAskIdentity,
  dailyKeyExpired,
  dailyReportKey,
  readDailyCreate,
  readDailyPublication,
} from "./daily-publication.ts";
import { type ReviewComment, readReviewComments } from "./daily-review-comments.ts";
import {
  type DailyPublicationJournal,
  withDailyPublicationDelivery,
} from "./daily-run-report-file.ts";
import { asObject, field } from "./json.ts";
import { readDocumentText } from "./record-doc.ts";
import {
  assertReportDestination,
  isolatedReportOrigin,
  reportFilePath,
} from "./report-destination.ts";

export type { ReviewComment } from "./daily-review-comments.ts";
export const DAILY_PROXY_ASK_PREFIX = "Owner proxy daily review and mode notice";
export { DAILY_REQUEST_KEY_TTL_MS, dailyReportKey } from "./daily-publication.ts";

export class DailyDispatchReadError extends Error {
  constructor(
    path: string,
    readonly status: number
  ) {
    super(`Dispatch ${path} did not succeed (status ${status})`);
  }
}

function normalizeLineEndings(value: string) {
  return value.replace(/\r\n?/g, "\n");
}

function publicationTextMatches(
  row: unknown,
  fieldName: "question" | "body",
  key: string,
  expected?: string
) {
  const value = field(row, fieldName);
  if (typeof value !== "string" || !value.trim()) return;
  const text = normalizeLineEndings(value);
  if (!text.split("\n").includes(`<!-- owner-proxy:${key} -->`)) return false;
  if (expected === undefined || text === normalizeLineEndings(expected)) return true;
}

interface ExpectedDailyAsk {
  issue: string;
  id?: string;
  question?: string;
}

function matchesDailyAsk(row: unknown, key: string, recipient: string, expected: ExpectedDailyAsk) {
  const match = publicationTextMatches(row, "question", key, expected.question);
  if (!match) return match;
  const askedOf = field(row, "asked_of");
  if (
    typeof askedOf === "string" &&
    askedOf.toLowerCase() === recipient &&
    (expected.id === undefined || field(row, "id") === expected.id)
  )
    return true;
}

function publicationWriter(row: unknown, fieldName = "author"): string | undefined {
  const author = asObject(field(row, fieldName));
  if (typeof author?.id !== "string" || !author.id.trim()) return;
  if (author.kind !== "session" && author.kind !== "user") return;
  const act = asObject(author.act);
  if (author.act != null && !act) return;
  const tokenId = act?.token_id;
  const tokenName = act?.token_name;
  if (
    (tokenId != null && typeof tokenId !== "string") ||
    (tokenName != null && typeof tokenName !== "string")
  )
    return;
  if (tokenId || tokenName) return;
  if (author.kind === "session") return author.id;
  if (!act) return;
  if (act.session_proven === true && typeof act.session === "string" && act.session.trim())
    return act.session;
}

function publicationReceiptId(row: unknown, issue: string, senders: ReadonlySet<string>) {
  const id = field(row, "id");
  if (
    typeof id !== "string" ||
    !id.trim() ||
    field(row, "issue_key") !== issue ||
    field(row, "artifact_id") != null
  )
    return;
  const sender = publicationWriter(row);
  if (typeof sender === "string" && senders.has(sender)) return id;
}

function readPublicationReceiptId(
  rows: readonly unknown[],
  issue: string,
  matches: (row: unknown) => boolean | undefined,
  senders: ReadonlySet<string>,
  path: string
): string | undefined {
  let incomplete = false;
  for (const row of rows) {
    const match = matches(row);
    if (match === false) continue;
    const id = match && publicationReceiptId(row, issue, senders);
    if (id) return id;
    incomplete = true;
  }
  if (incomplete)
    throw new DailyPublicationReceiptError(
      `Dispatch returned an incomplete publication receipt at ${path}`
    );
}

export function readDailyAskReceiptId(
  rows: readonly unknown[],
  key: string,
  recipient: string,
  senders: ReadonlySet<string>,
  path: string,
  expected: ExpectedDailyAsk
): string | undefined {
  return readPublicationReceiptId(
    rows,
    expected.issue,
    (row) => matchesDailyAsk(row, key, recipient, expected),
    senders,
    path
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

async function canonicalReviewMarkdown(markdown: string): Promise<string> {
  const result = await captureCommand(
    [
      "dispatch",
      "api",
      "--path",
      "/api/v1/markdown/round-trip",
      "--method",
      "POST",
      "--body-file",
      "-",
    ],
    { timeoutMs: 30_000, stdin: JSON.stringify({ markdown, new_document: true }) }
  );
  const answer = dispatchApiAnswer(result.code, result.stdout, result.stderr);
  const canonical = field(answer.body, "markdown");
  if (answer.status !== 200 || typeof canonical !== "string") {
    throw new Error("Dispatch could not render the saved review Markdown");
  }
  return normalizeLineEndings(canonical);
}

async function create(
  path: string,
  key: string,
  body: Record<string, unknown>,
  journal: DailyPublicationJournal,
  sender: string
) {
  const forgetUnsentAttempt = await journal.recordAttempt(sender);
  const result = await captureKeyedDispatchCreate(path, key, body, {
    timeoutMs: 30_000,
    keyedOutcome: true,
  });
  return readDailyCreate(result, {
    async unsent() {
      await forgetUnsentAttempt?.();
    },
    refused(code) {
      return journal.recordRefusal(code, forgetUnsentAttempt ? sender : undefined);
    },
    committed: journal.recordCommitted,
  });
}

export async function getDailyDispatch(path: string) {
  const result = await dispatch(path);
  if (result.status !== 200) throw new DailyDispatchReadError(path, result.status);
  return result.body;
}

export function dailyReviewDispatch(config: ProxyConfig, session: string) {
  const issue = DAILY_ISSUE_DESTINATION.exec(config.report_to ?? "")?.[1];
  if (config.report_to && !issue && !reportFilePath(config.report_to))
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
        const read = async () => {
          const meta = await dispatch(path);
          if (
            meta.status === 404 &&
            String(field(meta.body, "error")).startsWith("ARTIFACT_NOT_FOUND:")
          )
            return;
          const id = field(meta.body, "id");
          if (meta.status !== 200 || typeof id !== "string" || !id.trim())
            throw new Error(`Cannot read ${base}/artifact/${slug}`);
          const sender = publicationWriter(meta.body, "created_by");
          if (
            !sender ||
            (!journal.senders.has(sender) && !(journal.committed && !journal.senders.size))
          )
            throw new Error(
              `The existing document ${base}/artifact/${slug} has no matching writer`
            );
          const link = `${base}/artifact/${slug}`;
          const doc = await readDocumentText(dispatch, id, link);
          const actual = normalizeLineEndings(doc.markdown);
          if (
            actual !== normalizeLineEndings(markdown) &&
            actual !== (await canonicalReviewMarkdown(markdown))
          )
            throw new Error(`The existing document ${link} differs from the saved review`);
          return { id, link, doc };
        };
        const beforeAttempt = !journal.senders.size && !journal.committed && !journal.unknown;
        let result = await readDailyPublication(read, {
          committed: journal.committed,
          unknown: journal.unknown,
          onReadFailure(error) {
            if (beforeAttempt) throw error;
          },
        });
        if (result.state === "absent") {
          if (dailyKeyExpired(journal.firstAttemptAt, Date.now()))
            await journal.renewAfterAbsence();
          const requestKey =
            journal.generation === 0
              ? key
              : dispatchCreateKey("daily-review-document", key, String(journal.generation));
          await create(
            `${ownerPath}/artifacts`,
            requestKey,
            { name, content: markdown },
            journal,
            session
          );
          result = await readDailyPublication(read, journal);
        }
        if (result.state === "sent") return result.receipt;
        if (result.state === "absent") throw new Error(`Cannot confirm ${base}/artifact/${slug}`);
        if (result.state === "unknown" && journal.senders.size > 0) await journal.recordUnknown();
        throw new DispatchPublicationUnconfirmed(result.state, key);
      }
    );
  }

  async function createAsk({
    key,
    question,
    options,
    readOnly = false,
    recoverUnknown = false,
    onCommittedUnattributed,
    onUnknown,
  }: {
    key: string;
    question: string;
    options?: readonly string[];
    readOnly?: boolean;
    recoverUnknown?: boolean;
    onCommittedUnattributed?: (requestKey: string) => Promise<void>;
    onUnknown?: (requestKey: string) => Promise<void>;
  }) {
    if (!ownerPath || !base || !issue) throw new Error("Daily review asks require report_to");
    assertReportDestination(config);
    const target = { path: `${ownerPath}/asks`, link: base };
    const marker = `<!-- owner-proxy:${key} -->`;
    const body = `${DAILY_PROXY_ASK_PREFIX}\n\n${question}\n\n${marker}`;
    const recipient = config.owner.email.toLowerCase();
    const expected = { issue, question: body };
    const identity = dailyAskIdentity(isolatedReportOrigin(), base, recipient, key);
    const requestKey = dispatchCreateKey("daily-ask", base, recipient, key);
    const readCurrent = (journal: DailyPublicationJournal) => async () => {
      if (!journal.senders.size) return;
      const rows = await getDailyDispatch(target.path);
      if (!Array.isArray(rows)) throw new Error("Dispatch returned no review ask list");
      return readDailyAskReceiptId(rows, key, recipient, journal.senders, target.path, expected);
    };
    return withDailyPublicationDelivery(identity, async (journal) => {
      const read = readCurrent(journal);
      let recovered = await readDailyPublication(read, {
        committed: journal.committed,
        unknown: journal.unknown && !(recoverUnknown && journal.senders.size > 0),
        absenceProven: !readOnly && !dailyKeyExpired(journal.firstAttemptAt, Date.now()),
      });
      if (recovered.state === "absent") {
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
        const id =
          matchesDailyAsk(receipt, key, recipient, expected) &&
          publicationReceiptId(receipt, issue, journal.senders);
        if (id) return { id, link: `${target.link}/ask/${id}` };
        recovered = await readDailyPublication(read, journal);
      }
      if (recovered.state !== "sent") {
        if (recovered.state === "committed_unattributed" && onCommittedUnattributed) {
          await onCommittedUnattributed(requestKey);
          return;
        }
        if (recovered.state === "unknown") {
          await journal.recordUnknown();
          if (onUnknown) {
            await onUnknown(requestKey);
            return;
          }
        }
        throw new Error(`Cannot confirm daily proxy ask ${key}`);
      }
      return { id: recovered.receipt, link: `${target.link}/ask/${recovered.receipt}` };
    });
  }

  async function readDailyReport(markerKey: string, body: string, senders: ReadonlySet<string>) {
    if (!issue) throw new Error("Daily report delivery requires report_to");
    assertReportDestination(config);
    const path = `/api/v1/issues/${issue}/comments`;
    const rows = await getDailyDispatch(path);
    if (!Array.isArray(rows)) throw new Error(`Dispatch returned no comments list for ${issue}`);
    const marker = `<!-- owner-proxy:${markerKey} -->`;
    const expected = `${body}\n\n${marker}`;
    const id = readPublicationReceiptId(
      rows,
      issue,
      (row) => publicationTextMatches(row, "body", markerKey, expected),
      senders,
      path
    );
    if (id) return { link: `${base}/comment/${id}` };
  }

  return {
    async publishReview(day: string, markdown: string) {
      const { link, doc } = await artifact(`owner-proxy-review-${day}.md`, markdown);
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
        beforePost(): Promise<void>;
        recordRefusal(): Promise<void>;
        recordNativeRefusal(code: string): Promise<void>;
        recordCommitted(): Promise<void>;
      }
    ) {
      if (!issue) throw new Error("Daily report delivery requires report_to");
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
      let id: string | undefined;
      await readDailyCreate(result, {
        unsent: delivery.recordRefusal,
        refused: delivery.recordNativeRefusal,
        async committed(receipt) {
          if (publicationTextMatches(receipt, "body", markerKey, text)) {
            id = publicationReceiptId(receipt, issue, new Set([session]));
          }
          if (!id) await delivery.recordCommitted();
        },
      });
      if (id) return { link: `${base}/comment/${id}` };
    },
    async postReport(key: string, body: string) {
      if (!issue || !base) throw new Error("Daily report delivery requires report_to");
      assertReportDestination(config);
      const path = `/api/v1/issues/${issue}/comments`;
      const text = `${body}\n\n<!-- owner-proxy:${key} -->`;
      const requestKey = (generation: number) =>
        dailyReportKey(base, config.owner.email, generation ? `${key}:${generation}` : key);
      return withDailyPublicationDelivery(
        JSON.stringify([isolatedReportOrigin(), requestKey(0)]),
        async (journal) => {
          const read = () => readDailyReport(key, body, journal.senders);
          let recovered = await readDailyPublication(
            async () => (journal.senders.size ? read() : undefined),
            journal
          );
          if (recovered.state === "sent") return recovered.receipt;
          if (recovered.state === "absent") {
            if (dailyKeyExpired(journal.firstAttemptAt, Date.now()))
              await journal.renewAfterAbsence();
            const receipt = await create(
              path,
              requestKey(journal.generation),
              {
                body: text,
                mentions: [{ target: `person:${config.owner.email}` }],
              },
              journal,
              session
            );
            const id =
              publicationTextMatches(receipt, "body", key, text) &&
              publicationReceiptId(receipt, issue, journal.senders);
            if (id) return { link: `${base}/comment/${id}` };
            recovered = await readDailyPublication(read, journal);
            if (recovered.state === "sent") return recovered.receipt;
          }
          if (recovered.state === "absent")
            throw new Error(`Cannot confirm the report on ${issue}`);
          if (recovered.state === "unknown") await journal.recordUnknown();
          throw new DispatchPublicationUnconfirmed(recovered.state, requestKey(journal.generation));
        }
      );
    },
  };
}
