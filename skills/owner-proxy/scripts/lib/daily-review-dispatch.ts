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
import type { ProxyEntry } from "./entry.ts";
import { asObject, field } from "./json.ts";
import { readDocumentText } from "./record-doc.ts";
import { assertReportDestination, isolatedReportOrigin } from "./report-destination.ts";
import { withDailyAskDelivery } from "./run-report-file.ts";

export type { ReviewComment } from "./daily-review-comments.ts";

export const DAILY_PROXY_ASK_PREFIX = "Owner proxy daily review and mode notice";

async function dispatch(path: string) {
  const result = await captureCommand(["dispatch", "api", "--path", path], { timeoutMs: 30_000 });
  if (result.code === 1 && result.stdout.trim().startsWith("ARTIFACT_NOT_FOUND:")) {
    return { status: 404, body: { error: result.stdout.trim() } };
  }
  return dispatchApiAnswer(result.code, result.stdout, result.stderr);
}

async function create(path: string, key: string, body: Record<string, unknown>) {
  const result = await captureKeyedDispatchCreate(path, key, body, { timeoutMs: 30_000 });
  return dispatchApiAnswer(result.code, result.stdout, result.stderr);
}

async function get(path: string) {
  const result = await dispatch(path);
  if (result.status !== 200)
    throw new Error(`Dispatch ${path} did not succeed (status ${result.status})`);
  return result.body;
}

export function dailyReviewDispatch(
  config: ProxyConfig,
  session: string,
  records: readonly ProxyEntry[]
) {
  const parents = new Set([
    session,
    ...records
      .filter((entry) => entry.kind === "proxy" && entry.type === "start")
      .map((entry) => entry.session),
  ]);
  function publishedByProxy(row: unknown, senders?: ReadonlySet<string>): boolean {
    const author = asObject(field(row, "author"));
    if (author?.kind === "session" && typeof author.id === "string")
      return parents.has(author.id) || senders?.has(author.id) === true;
    const act = asObject(author?.act);
    return (
      act?.session_proven === true &&
      typeof act.session === "string" &&
      (parents.has(act.session) || senders?.has(act.session) === true)
    );
  }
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
    let meta = await dispatch(path);
    if (
      meta.status !== 200 &&
      !String(field(meta.body, "error")).startsWith("ARTIFACT_NOT_FOUND:")
    ) {
      throw new Error(`Cannot read ${base}/artifact/${slug}`);
    }
    if (meta.status !== 200) {
      await create(
        `${ownerPath}/artifacts`,
        dispatchCreateKey("daily-review-document", base, config.owner.email.toLowerCase(), name),
        { name, content: markdown }
      );
      meta = await dispatch(path);
    }
    const id = field(meta.body, "id");
    if (meta.status !== 200 || typeof id !== "string")
      throw new Error(`Cannot confirm ${base}/artifact/${slug}`);
    return { id, link: `${base}/artifact/${slug}` };
  }

  async function createAsk({
    key,
    question,
    options,
  }: {
    key: string;
    question: string;
    options?: readonly string[];
  }) {
    if (!ownerPath || !base) throw new Error("Daily review asks require report_to");
    assertReportDestination(config);
    const target = { path: `${ownerPath}/asks`, link: base };
    const marker = `<!-- owner-proxy:${key} -->`;
    const body = `${DAILY_PROXY_ASK_PREFIX}\n\n${question}\n\n${marker}`;
    const recipient = config.owner.email.toLowerCase();
    const identity = JSON.stringify([isolatedReportOrigin(), base, recipient, key]);
    const readCurrent = async (senders: ReadonlySet<string>) => {
      const rows = await get(target.path);
      if (!Array.isArray(rows)) throw new Error("Dispatch returned no review ask list");
      return rows.find((row) => {
        const askedOf = field(row, "asked_of");
        return (
          publishedByProxy(row, senders) &&
          String(field(row, "question")).includes(marker) &&
          typeof askedOf === "string" &&
          askedOf.toLowerCase() === recipient
        );
      });
    };
    return withDailyAskDelivery(identity, async (senders, recordAttempt) => {
      let id = field(await readCurrent(senders), "id");
      if (typeof id !== "string") {
        // Preserve every attempted sender for readback, even when the source lost its answer.
        await recordAttempt(session);
        const result = await create(
          target.path,
          dispatchCreateKey("daily-ask", base, recipient, key),
          {
            question: body,
            asked_of: recipient,
            ...(options && { options: options.map((label) => ({ label })) }),
          }
        );
        id =
          (result.status === 200 ? field(result.body, "id") : undefined) ??
          field(await readCurrent(senders), "id");
      }
      if (typeof id !== "string") throw new Error(`Cannot confirm daily proxy ask ${key}`);
      return { id, link: `${target.link}/ask/${id}` };
    });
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
    openAsk: createAsk,
    async readAsk(id: string): Promise<ModeHoldAnswer | undefined> {
      const response = await get(`/api/v1/asks/${encodeURIComponent(id)}`);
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
      return readReviewComments(document, get);
    },
    async postReport(
      key: string,
      body: string,
      delivery?: { senders: ReadonlySet<string>; beforePost(): Promise<void> }
    ) {
      if (!issue) throw new Error("Daily report delivery requires report_to");
      assertReportDestination(config);
      const path = `/api/v1/issues/${issue}/comments`;
      const marker = `<!-- owner-proxy:${key} -->`;
      const readCurrent = async () => {
        const rows = await get(path);
        if (!Array.isArray(rows))
          throw new Error(`Dispatch returned no comments list for ${issue}`);
        return field(
          rows.find(
            (row) =>
              publishedByProxy(row, delivery?.senders) &&
              String(field(row, "body")).includes(marker)
          ),
          "id"
        );
      };
      let id = await readCurrent();
      if (typeof id !== "string") {
        await delivery?.beforePost();
        const result = await create(
          path,
          dispatchCreateKey("daily-report", issue, config.owner.email.toLowerCase(), key),
          {
            body: `${body}\n\n${marker}`,
            mentions: [{ target: `person:${config.owner.email}` }],
          }
        );
        id =
          (result.status === 200 ? field(result.body, "id") : undefined) ?? (await readCurrent());
      }
      if (typeof id !== "string") throw new Error(`Cannot confirm the report on ${issue}`);
      return { link: `${base}/comment/${id}` };
    },
  };
}
