import { captureCommand, type DispatchGet, dispatchApiAnswer } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import type { ModeHoldAnswer } from "./daily-mode-holds.ts";
import { type ReviewComment, readReviewComments } from "./daily-review-comments.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject, field } from "./json.ts";
import { readDocumentText } from "./record-doc.ts";

export type { ReviewComment } from "./daily-review-comments.ts";

export const DAILY_PROXY_ASK_PREFIX = "Owner proxy daily review and mode notice";

async function dispatch(path: string, input?: Record<string, unknown>) {
  const result = await captureCommand(
    ["dispatch", "api", "--path", path, ...(input ? ["--method", "POST", "--body-file", "-"] : [])],
    { timeoutMs: 30_000, stdin: input && JSON.stringify(input) }
  );
  if (result.code === 1 && result.stdout.trim().startsWith("ARTIFACT_NOT_FOUND:")) {
    return { status: 404, body: { error: result.stdout.trim() } };
  }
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
  function publishedByProxy(row: unknown): boolean {
    const author = asObject(field(row, "author"));
    if (author?.kind === "session" && typeof author.id === "string") return parents.has(author.id);
    const act = asObject(author?.act);
    return (
      act?.session_proven === true && typeof act.session === "string" && parents.has(act.session)
    );
  }
  const issue = /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)$/.exec(config.report_to ?? "")?.[1];
  if (config.report_to && !issue)
    throw new Error("Daily reports need report_to to name a Dispatch issue");
  const project =
    /^dispatch:\/\/([A-Z][A-Z0-9]*)(?:\/|$)/.exec(config.ledger)?.[1] ?? config.report_project;
  const ownerPath = issue ? `/api/v1/issues/${issue}` : project && `/api/v1/projects/${project}`;
  const base = issue ? `dispatch://${issue}` : project && `dispatch://${project}`;

  async function artifact(name: string, markdown: string) {
    if (!ownerPath || !base)
      throw new Error("Daily reviews need a Dispatch issue or report project");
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
      const owner = issue ? ["--issue", issue] : ["--project", String(project)];
      await captureCommand(
        ["dispatch", "artifact", ...owner, "--name", name, "--content-file", "-"],
        {
          timeoutMs: 30_000,
          stdin: markdown,
        }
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
    const target = issue
      ? { path: `${ownerPath}/asks`, link: base }
      : await artifact("owner-proxy-notices.md", "# Owner proxy notices\n").then(
          ({ id, link }) => ({ path: `/api/v1/artifacts/${id}/asks`, link })
        );
    const marker = `<!-- owner-proxy:${key} -->`;
    const body = `${DAILY_PROXY_ASK_PREFIX}\n\n${question}\n\n${marker}`;
    const readCurrent = async () => {
      const rows = await get(target.path);
      if (!Array.isArray(rows)) throw new Error("Dispatch returned no review ask list");
      return rows.find(
        (row) =>
          publishedByProxy(row) &&
          String(field(row, "question")).includes(marker) &&
          field(row, "asked_of") === config.owner.email
      );
    };
    const prior = await readCurrent();
    let id = field(prior, "id");
    if (typeof id !== "string") {
      const result = await dispatch(target.path, {
        question: body,
        asked_of: config.owner.email,
        ...(options && { options: options.map((label) => ({ label })) }),
      });
      id = field(result.body, "id") ?? field(await readCurrent(), "id");
    }
    if (typeof id !== "string") throw new Error(`Cannot confirm daily proxy ask ${key}`);
    return { id, link: `${target.link}/ask/${id}` };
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
    async postReport(key: string, body: string) {
      if (!issue) {
        const report = await artifact(`owner-proxy-${key}.md`, `${body.trimEnd()}\n`);
        const ask = await createAsk({ key, question: `Read the [daily report](${report.link}).` });
        return { link: report.link, askId: ask.id };
      }
      const path = `/api/v1/issues/${issue}/comments`;
      const marker = `<!-- owner-proxy:${key} -->`;
      const readCurrent = async () => {
        const rows = await get(path);
        if (!Array.isArray(rows))
          throw new Error(`Dispatch returned no comments list for ${issue}`);
        return field(
          rows.find((row) => publishedByProxy(row) && String(field(row, "body")).includes(marker)),
          "id"
        );
      };
      let id = await readCurrent();
      if (typeof id !== "string") {
        const result = await dispatch(path, {
          body: `${body}\n\n${marker}`,
          mentions: [{ target: `person:${config.owner.email}` }],
        });
        id = field(result.body, "id") ?? (await readCurrent());
      }
      if (typeof id !== "string") throw new Error(`Cannot confirm the report on ${issue}`);
      return { link: `${base}/comment/${id}` };
    },
  };
}
