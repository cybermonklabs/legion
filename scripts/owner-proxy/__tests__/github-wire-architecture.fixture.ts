import { createHash } from "node:crypto";
import { field, stringField } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import type { GithubWireRoute } from "./github-wire-wake-driver.ts";

const date = "2026-12-01T00:00:00Z";
const fallbackRevision = "e".repeat(40);
const gitSha = /^[a-f\d]{40}$/;
const architecturePath = /^(?:[^/]+\/)*ARCHITECTURE\.md$/;

function shellLiteral(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

export interface GithubArchitectureReplies {
  architecture: Record<string, unknown>;
  thread: Record<string, unknown>;
  history: Record<string, unknown>;
}

export function githubArchitectureFixture(routes: readonly GithubWireRoute[]) {
  const repositories = new Map<
    string,
    { path: string; reply: GithubWireRoute["responses"][number] }[]
  >();
  for (const route of routes) {
    const url = new URL(route.url);
    const match = /^\/repos\/([\w.-]+\/[\w.-]+)(.*)$/.exec(url.pathname);
    const [reply] = route.responses;
    if (route.method !== "GET" || url.origin !== "https://api.github.com" || !match || !reply)
      continue;
    const [, repository, path] = match;
    const entries = repositories.get(repository) ?? [];
    entries.push({ path: path + url.search, reply });
    repositories.set(repository, entries);
  }

  const cases: string[] = [];
  const threadCases: string[] = [];
  const replies: GithubArchitectureReplies = {
    architecture: {},
    thread: {},
    history: {},
  };
  const answer = (pattern: string, data: unknown) =>
    `  ${pattern}) printf 'HTTP/1.1 200 OK\\r\\n\\r\\n%s\\n' ${shellLiteral(JSON.stringify(data))} ;;`;
  for (const [repository, entries] of repositories) {
    const root = `repos/${repository}`;
    const reply = (path: string, data: unknown) => {
      replies.architecture[root + path] ??= data;
      cases.push(answer(shellLiteral(root + path), data));
    };
    const files = entries.flatMap(({ path, reply }) => {
      const url = new URL(path, "https://api.github.com");
      const file = decodeURIComponent(url.pathname).replace(/^\/contents\//, "");
      const revision = url.searchParams.get("ref");
      return url.pathname.startsWith("/contents/") &&
        architecturePath.test(file) &&
        revision &&
        gitSha.test(revision) &&
        (reply.status ?? 200) === 200 &&
        typeof reply.body === "string"
        ? [{ file, revision, content: reply.body }]
        : [];
    });
    const snapshot = files[0]?.revision ?? fallbackRevision;
    const tree = createHash("sha1").update(`${repository}:${snapshot}:tree`).digest("hex");
    const treeFiles = [];
    reply("", { full_name: repository, default_branch: "main" });
    for (const { path, reply: thread } of entries) {
      if (
        /^\/pulls\/\d+\/(?:reviews|comments)\?per_page=100(?:&page=\d+)?$/.test(path) &&
        (thread.status ?? 200) === 200 &&
        Array.isArray(thread.json)
      ) {
        const pagePath = path.includes("&page=") ? path : `${path}&page=1`;
        replies.thread[root + pagePath] ??= thread.json;
        threadCases.push(answer(shellLiteral(root + pagePath), thread.json));
      }
    }
    for (const { path, reply: pull } of entries) {
      if (!/^\/pulls\/\d+$/.test(path) || typeof field(pull.json, "number") !== "number") continue;
      const head = stringField(field(pull.json, "head"), "sha");
      if (!gitSha.test(head)) continue;
      reply(path, {
        number: field(pull.json, "number"),
        state: field(pull.json, "state"),
        merged: field(pull.json, "merged"),
        head: { sha: head },
        base: {
          ref: "main",
          sha: stringField(field(pull.json, "base"), "sha"),
          repo: { full_name: repository },
        },
      });
    }
    reply("/git/ref/heads/main", {
      ref: "refs/heads/main",
      object: { type: "commit", sha: snapshot },
    });
    const historyPrefix = `${root}/commits?sha=${snapshot}&until=`;
    const history = [{ sha: snapshot }];
    replies.history[historyPrefix] = history;
    cases.push(answer(`${shellLiteral(historyPrefix)}*${shellLiteral("&per_page=1")}`, history));
    reply(`/git/commits/${snapshot}`, { sha: snapshot, tree: { sha: tree }, committer: { date } });
    for (const { file, revision, content } of files) {
      if (revision !== snapshot) continue;
      const bytes = Buffer.from(content);
      const size = bytes.length;
      const sha = createHash("sha1").update(`blob ${size}\0`).update(bytes).digest("hex");
      treeFiles.push({ path: file, mode: "100644", type: "blob", sha, size });
      const query = new URLSearchParams({ sha: snapshot, path: file, per_page: "1" });
      reply(`/commits?${query}`, [{ sha: snapshot, commit: { committer: { date } } }]);
      reply(`/git/blobs/${sha}`, {
        sha,
        size,
        encoding: "base64",
        content: bytes.toString("base64"),
      });
    }
    reply(`/git/trees/${tree}?recursive=1`, { sha: tree, truncated: false, tree: treeFiles });
  }
  const executable = `#!/bin/sh
set -eu
if [ "$#" -eq 3 ] && [ "$1 $2" = 'api --include' ]; then
  case "$3" in
${threadCases.join("\n")}
    *) printf 'Unscripted fixture GitHub owner thread read: %s\\n' "$3" >&2; exit 77 ;;
  esac
  exit
fi
if [ "$#" -ne 7 ] || [ "$1 $2 $3 $4 $5 $6" != 'api --hostname github.com --method GET --include' ]; then
  printf 'Unexpected fixture GitHub arguments: %s\\n' "$*" >&2
  exit 77
fi
case "$7" in
${cases.join("\n")}
  *) printf 'Unscripted fixture GitHub architecture read: %s\\n' "$7" >&2; exit 77 ;;
esac
`;
  return { executable, replies };
}

export function replyGithubArchitecture(args: string[], replies: GithubArchitectureReplies) {
  const failure = (stderr: string) => ({ stdout: "", stderr: `${stderr}\n`, exitCode: 77 });
  let data: unknown;
  if (args.length === 3 && args[0] === "api" && args[1] === "--include") {
    const path = args[2];
    if (!Object.hasOwn(replies.thread, path)) {
      return failure(`Unscripted fixture GitHub owner thread read: ${path}`);
    }
    data = replies.thread[path];
  } else if (
    args.length === 7 &&
    args.slice(0, 6).join(" ") === "api --hostname github.com --method GET --include"
  ) {
    const path = args[6];
    if (Object.hasOwn(replies.architecture, path)) data = replies.architecture[path];
    if (data === undefined && path.endsWith("&per_page=1")) {
      const prefix = Object.keys(replies.history).find((key) => path.startsWith(key));
      if (prefix) data = replies.history[prefix];
    }
    if (data === undefined) return failure(`Unscripted fixture GitHub architecture read: ${path}`);
  } else {
    return failure(`Unexpected fixture GitHub arguments: ${args.join(" ")}`);
  }
  return {
    stdout: `HTTP/1.1 200 OK\r\n\r\n${JSON.stringify(data)}\n`,
    stderr: "",
    exitCode: 0,
  };
}
