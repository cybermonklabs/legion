import type { ProxyConfig } from "../../lib/config.ts";
import { field, stringField } from "../../lib/json.ts";
import type { DispatchRead } from "../dispatch/transport.ts";
import type { ArgumentEntry } from "../github/packets.ts";
import { type GitHubRead, GitHubReadError, githubReadError } from "../github/transport.ts";
import { type PullTarget, pullPath, reviewRows } from "./review-api.ts";

export interface ReviewEvidence {
  link: string;
  text: string;
}

interface LinkedDecision {
  issue: string;
  id?: string;
  ref: string;
}

const issueKey = /^[A-Z][A-Z\d]*-\d+$/;
const askId = /^[a-f\d]{8}-(?:[a-f\d]{4}-){3}[a-f\d]{12}$/i;

export function linkedDecisions(
  text: string,
  dispatchUrl = process.env.DISPATCH_URL
): LinkedDecision[] {
  const origin = dispatchUrl ? URL.parse(dispatchUrl)?.origin : undefined;
  const links = new Map<string, LinkedDecision>();
  for (const match of text.matchAll(/(?:dispatch|https):\/\/[^\s<>()[\]{}"'`,;]+/g)) {
    const url = URL.parse(match[0].replace(/[.!:]+$/, ""));
    if (!url) continue;
    const parts = url.pathname.split("/").filter(Boolean);
    let issue: string | undefined;
    let id: string | undefined;
    if (url.protocol === "dispatch:") {
      issue = url.hostname.toUpperCase();
      if (parts[0] === "ask" || (parts[0] === "artifact" && parts[2] === "ask")) id = parts.at(-1);
    } else if (url.origin === origin && parts[0] === "issues") {
      issue = parts[1];
      id = parts[2] === "asks" ? parts[3] : (url.searchParams.get("ask") ?? undefined);
    }
    if (!issue || !issueKey.test(issue) || (id !== undefined && !askId.test(id))) continue;
    const ref = `dispatch://${issue}${id ? `/ask/${id}` : ""}`;
    links.set(ref, { issue, id, ref });
  }
  return [...links.values()];
}

export async function readDecisionWords(
  read: DispatchRead,
  config: ProxyConfig,
  decisions: readonly LinkedDecision[],
  evidence: ReviewEvidence[],
  argument: ArgumentEntry[],
  invalidate: (path: string, reason?: string, answeredWithoutFact?: true) => Promise<void>
) {
  for (const { issue, id, ref } of decisions) {
    if (!id) continue;
    const path = `/api/v1/asks/${id}`;
    const reply = await read(config, path).catch((error: unknown) => {
      const message = error instanceof Error ? error.message : String(error);
      throw new Error(`Dispatch ${path}: ${message}`, { cause: error });
    });
    const ask = field(reply, "ask");
    if (field(ask, "id") !== id || field(ask, "issue_key") !== issue) {
      const message = `Dispatch ${path}: did not return the linked decision`;
      await invalidate(path, message, true);
      throw new Error(message);
    }
    const answer = field(ask, "answer");
    if (stringField(answer, "user").toLowerCase() === config.owner.email.toLowerCase()) {
      const selected = field(answer, "selected");
      const labels = Array.isArray(selected)
        ? selected.filter((label): label is string => typeof label === "string" && !!label.trim())
        : [];
      const text = [stringField(answer, "text"), ...labels].filter(Boolean).join("\n");
      if (text) evidence.push({ link: ref, text });
    }
    const question = stringField(ask, "question");
    if (question) argument.push({ source: ref, id, field: "question", text: question });
    const options = field(ask, "options");
    if (Array.isArray(options) && options.length) {
      const text = options
        .map((option) =>
          [stringField(option, "label"), stringField(option, "description")]
            .filter(Boolean)
            .join("\n")
        )
        .filter(Boolean)
        .join("\n\n");
      if (text) argument.push({ source: ref, id, field: "options", text });
    }
  }
}

export async function readDiscussion(
  read: GitHubRead,
  config: ProxyConfig,
  target: PullTarget,
  item: string,
  author: string,
  evidence: ReviewEvidence[],
  argument: ArgumentEntry[],
  invalidate: (path: string, reason?: string, answeredWithoutFact?: true) => Promise<void>
) {
  const owner = config.owner.github.toLowerCase();
  const routes = [
    [`/repos/${target.repository}/issues/${target.number}/comments`, "issuecomment"],
    [`${pullPath(target)}/reviews`, "pullrequestreview"],
    [`${pullPath(target)}/comments`, "discussion_r"],
  ];
  const failures = new Set<string>();
  const unreadPages = new Map<string, { message: string; answered?: true }>();
  for (const [path, anchor] of routes) {
    let current = `${path}?per_page=100`;
    const pageRead: GitHubRead = (...args) => {
      current = args[2];
      return read(...args);
    };
    const failed = (message: string, page = current, answered?: true) => {
      failures.add(message);
      if (answered || !unreadPages.has(page)) unreadPages.set(page, { message, answered });
    };
    try {
      for await (const row of reviewRows(pageRead, config, target.repository, current)) {
        const login = stringField(field(row, "user"), "login").toLowerCase();
        if (!login) {
          failed(`${current} returned a discussion entry without an author`, current, true);
          continue;
        }
        if (login !== author && login !== owner) continue;
        const body = field(row, "body");
        if (body === null || body === "") continue;
        if (typeof body !== "string") {
          failed(`${current} returned a discussion entry with unreadable text`, current, true);
          continue;
        }
        const id = field(row, "id");
        if (typeof id !== "number" || !Number.isSafeInteger(id) || id <= 0) {
          failed(`${current} returned a discussion entry without an ID`, current, true);
          continue;
        }
        const link = `${item}#${anchor}${anchor === "discussion_r" ? "" : "-"}${id}`;
        if (login === author)
          argument.push({ source: link, id: String(id), field: "body", text: body });
        else evidence.push({ link, text: body });
      }
    } catch (error) {
      const page = error instanceof GitHubReadError ? error.path : current;
      const message = error instanceof Error ? error.message : String(error);
      const named =
        message.startsWith(`GitHub ${page}: `) || message.startsWith(`GitHub ${page} returned `);
      failed(named ? message : githubReadError(page, error).message, page);
    }
  }
  for (const [path, { message, answered }] of unreadPages)
    await invalidate(path, message, answered);
  return [...failures];
}
