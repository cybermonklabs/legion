import { captureCommand, Unreadable } from "../../lib/commands.ts";
import { field, stringField } from "../../lib/json.ts";
import type { GhGet } from "./coverage.ts";
import type { RecordHistory, RecordVersion } from "./outcome.ts";

const GIT_TIMEOUT_MS = 60_000;
const PAGE = 100;
const SESSION_LINE = /^Session:[ \t]*(\S+)[ \t]*$/m;
const HEADER = /^\[(\d{4}-\d{2}-\d{2}T[^\]\s]+)\] (.+?) \[(?:reply in thread [^\]]*|top-level)\]$/m;
export function rfc3339(time: number): string {
  return new Date(time).toISOString().replace(/\.000Z$/, "Z");
}

export function renderHeader(line: string): { ts: string; author: string } | null {
  const match = HEADER.exec(line);
  if (match === null || Number.isNaN(Date.parse(match[1] as string))) return null;
  return { ts: match[1] as string, author: match[2] as string };
}

export function githubHistory(repository: string, gh: GhGet): RecordHistory {
  return async (path, since, until) => {
    const listed: { sha: string; at: string; message: string }[] = [];
    for (let page = 1; ; page += 1) {
      const query = new URLSearchParams({
        path,
        since,
        until,
        per_page: String(PAGE),
        page: String(page),
      });
      const route = `repos/${repository}/commits?${query}`;
      const r = await gh(route);
      if (r.status !== 200 || !Array.isArray(r.body)) {
        throw new Unreadable(`${route} answered ${r.status}`);
      }
      for (const row of r.body) {
        const sha = stringField(row, "sha");
        const at = stringField(field(field(row, "commit"), "committer"), "date");
        if (sha === "" || Number.isNaN(Date.parse(at)))
          throw new Unreadable(`${route} gave a commit with no sha or date`);
        listed.push({ sha, at, message: stringField(field(row, "commit"), "message") });
      }
      if (r.body.length < PAGE) break;
    }
    const encoded = path.split("/").map(encodeURIComponent).join("/");
    const versions: RecordVersion[] = [];
    for (const commit of listed.reverse()) {
      const route = `repos/${repository}/contents/${encoded}?ref=${commit.sha}`;
      const r = await gh(route);
      if (r.status === 404) continue;
      const content = field(r.body, "content");
      if (
        r.status !== 200 ||
        typeof content !== "string" ||
        field(r.body, "encoding") !== "base64"
      ) {
        throw new Unreadable(`${route} answered ${r.status} with no base64 content`);
      }
      versions.push({
        commit: commit.sha,
        at: rfc3339(Date.parse(commit.at)),
        session: SESSION_LINE.exec(commit.message)?.[1] ?? null,
        text: Buffer.from(content, "base64").toString("utf8"),
      });
    }
    return versions;
  };
}

export function gitHistory(clone: string): RecordHistory {
  const git = async (args: string[], stdin?: string): Promise<string> => {
    const r = await captureCommand(["git", "-C", clone, ...args], {
      timeoutMs: GIT_TIMEOUT_MS,
      stdin,
    });
    if (r.timedOut || r.code !== 0) {
      throw new Unreadable(
        `git ${args.join(" ")} ${r.timedOut ? "ran past its limit" : `exited ${r.code}: ${r.stderr.trim()}`}`
      );
    }
    return r.stdout;
  };
  return async (path, since, until) => {
    const fields = (
      await git([
        "log",
        "-z",
        "--reverse",
        "--diff-filter=ACMRTUXB",
        `--since=${since}`,
        `--until=${until}`,
        "--format=%H%x00%cI%x00%B",
        "--",
        path,
      ])
    ).split("\0");
    const listed: { commit: string; at: string; message: string }[] = [];
    for (let i = 0; i + 2 < fields.length; i += 3) {
      listed.push({
        commit: (fields[i] as string).trim(),
        at: fields[i + 1] as string,
        message: fields[i + 2] as string,
      });
    }
    if (listed.length === 0) return [];
    const batch = Buffer.from(
      await git(["cat-file", "--batch"], listed.map((c) => `${c.commit}:${path}\n`).join("")),
      "utf8"
    );
    const versions: RecordVersion[] = [];
    let offset = 0;
    for (const { commit, at, message } of listed) {
      const eol = batch.indexOf(10, offset);
      const header = batch.subarray(offset, eol === -1 ? undefined : eol).toString("utf8");
      const size = /^[0-9a-f]+ blob (\d+)$/.exec(header)?.[1];
      if (eol === -1 || size === undefined) {
        throw new Unreadable(`git cat-file read ${commit}:${path} as ${header}`);
      }
      const end = eol + 1 + Number(size);
      if (batch[end] !== 10) throw new Unreadable(`${commit}:${path} is not text in UTF 8`);
      versions.push({
        commit,
        at: rfc3339(Date.parse(at)),
        session: SESSION_LINE.exec(message)?.[1] ?? null,
        text: batch.subarray(eol + 1, end).toString("utf8"),
      });
      offset = end + 1;
    }
    return versions;
  };
}
