import {
  basename,
  INERT_PROGRAM,
  type ShellRun,
  scanShell,
  shellRuns,
} from "./controller-shell-scan";
import { ghFieldBody } from "./gh-api";
import { type Selection, selectedOperation } from "./gh-graphql";
import type { WriteCandidate } from "./own-work-search-discovery";
import { githubApiRequest } from "./own-work-search-sources";

/** A GitHub object a read observed or a write may change. `node` is its GraphQL id; `parent`, for
 * a review, comment, thread or label reached through another object, that object. */
export type ReadObject = {
  repository?: string;
  kind: string;
  id?: string;
  node?: string;
  parent?: ReadObject;
  immutable?: boolean;
};
export type RecordedWrite = { source: WriteCandidate; targets: ReadObject[] };

/** Recorded text that can reach GitHub. The discovery query keeps a call by the same test. */
export const githubCapable =
  /\bgh\b|\bgit\b[\s\S]*\bpush\b|\bjj\b[\s\S]*\bpush\b|\bcurl\b|\bwget\b|github|octokit/i;

const object = (value: unknown): value is Record<string, unknown> =>
  value !== null && typeof value === "object" && !Array.isArray(value);
// An expanded or unknown method may write.
const mutable = (method: string) => !["GET", "HEAD", "OPTIONS"].includes(method.toUpperCase());
// The shell scanner writes an unknown character for each expansion.
const uncertain = (value: string | undefined) =>
  value === undefined || value.includes("\0") || value.includes("\ufffd");
const children: Record<string, true> = { thread: true, review: true, comment: true, label: true };
const child = (kind: string) => Object.hasOwn(children, kind);
/** Any object of the repository, or of every repository where it is unknown. */
const everything = (repository?: string): ReadObject => ({ repository, kind: "repository-tree" });
const unknown: ReadObject = { kind: "unknown" };
/** A new object changes the repository's lists, not an object that already exists. */
const lists = (repository?: string): ReadObject => ({ repository, kind: "endpoint" });

export const pullObject = (repository: string, number: string | number): ReadObject => ({
  repository: repository.toLowerCase(),
  kind: "pull",
  id: String(number),
});
export const objectKey = (target: ReadObject) =>
  target.node
    ? `node:${target.node}`
    : `${target.repository ?? "?"}:${target.kind}:${target.id ?? "?"}`;

/** A repository as `OWNER/REPO`, `[HOST/]OWNER/REPO`, a GitHub URL or a git remote names it. */
export function repositoryName(value: string | undefined) {
  if (uncertain(value)) return undefined;
  const match =
    /^(?:(?:https?:\/\/|ssh:\/\/git@|git@)?github\.com[:/])?([^/\s]+\/[^/\s]+?)(?:\.git)?\/?$/.exec(
      value ?? ""
    );
  return match?.[1]?.toLowerCase();
}

const githubPrograms = /^(?:gh|git|jj|curl|wget|http|https)$/;
const interpreters = /^(?:python[0-9.]*|node|nodejs|bun|deno|perl|ruby|php|pwsh|osascript)$/;

/** The object a REST path names: a pull request or issue (one number space), a comment, a label,
 * a ref, an immutable commit, or another endpoint of the repository. */
export function restObject(endpoint: string): ReadObject {
  const path = endpoint.replace(/^https:\/\/api\.github\.com\//, "").replace(/^\//, "");
  const [route = ""] = path.split("?");
  const match = /^repos\/([^/]+\/[^/]+)(?:\/(.*))?$/.exec(route);
  if (!match || uncertain(match[1])) return { kind: "unknown" };
  const repository = /[{}]/.test(match[1] ?? "") ? undefined : match[1]?.toLowerCase();
  const parts = (match[2] ?? "").split("/");
  if ((parts[0] === "pulls" || parts[0] === "issues") && /^\d+$/.test(parts[1] ?? ""))
    return { repository, kind: "pull", id: parts[1] };
  if ((parts[0] === "pulls" || parts[0] === "issues") && parts[1] === "comments")
    return { repository, kind: "comment", id: parts[2] };
  if (parts[0] === "labels")
    return { repository, kind: "label", id: parts.slice(1).join("/") || undefined };
  if (parts[0] === "git" && /^(?:ref|refs|matching-refs)$/.test(parts[1] ?? ""))
    return { repository, kind: "ref", id: parts.slice(2).join("/") || undefined };
  if (parts[0] === "commits" && /^[0-9a-f]{40}$/.test(parts[1] ?? ""))
    return { repository, kind: "commit", id: parts[1], immutable: true };
  if (parts[0] === "contents" && /[?&]ref=[0-9a-f]{40}(?:&|$)/.test(path))
    return { repository, kind: "commit", id: path, immutable: true };
  return { repository, kind: "endpoint", id: route };
}

/** The operation a GraphQL request body selects, with its variables bound. */
export function graphqlBody(body: Record<string, unknown>) {
  const { query, operationName, variables, ...flat } = body;
  if (typeof query !== "string") return undefined;
  return selectedOperation(
    query,
    { ...flat, ...(object(variables) ? variables : {}) },
    typeof operationName === "string" ? operationName : undefined
  );
}

/** Each mutation field's target, by the node ids of its input. A repository or ref id can move
 * a branch, so it may change any of the repository's objects; a mutation without such an id may
 * change anything. */
function graphTargets(fields: Selection): ReadObject[] {
  const targets: ReadObject[] = [];
  for (const field of fields) {
    const input = field.arguments?.input;
    const ids = object(input)
      ? Object.entries(input).filter(([key]) =>
          /^(?:threadId|pullRequestReviewId|pullRequestReviewCommentId|commentId|pullRequestId|issueId|labelableId|subjectId|labelId|labelIds|repositoryId|refId|id)$/.test(
            key
          )
        )
      : [];
    if (!ids.length) {
      targets.push(unknown);
      continue;
    }
    for (const [key, value] of ids) {
      if (key === "repositoryId" || key === "refId") {
        targets.push(everything());
        continue;
      }
      const kind = /^thread/.test(key)
        ? "thread"
        : /^label/.test(key)
          ? "label"
          : /Comment|^comment/.test(key)
            ? "comment"
            : key === "pullRequestReviewId"
              ? "review"
              : key === "id"
                ? "unknown"
                : "pull";
      for (const id of Array.isArray(value) ? value : [value])
        targets.push(typeof id === "string" && !uncertain(id) ? { kind, node: id } : { kind });
    }
  }
  return targets;
}

function apiTargets(endpoint: string, method: string, body?: Record<string, unknown>) {
  const path = endpoint.replace(/^https:\/\/api\.github\.com\//, "").replace(/^\//, "");
  if (path === "graphql") {
    const operation = body && graphqlBody(body);
    if (operation?.kind === "query") return [];
    return operation?.kind === "mutation" ? graphTargets(operation.fields) : [unknown];
  }
  if (!mutable(method)) return [];
  if (uncertain(path)) return [unknown];
  // A write outside repositories, such as a gist or a notification, changes no repository object.
  if (!/^repos(?:itories)?\//.test(path)) return [];
  const target = restObject(path);
  return [child(target.kind) || target.kind === "pull" ? target : everything(target.repository)];
}

// The gh subcommands that only read, by group; any other subcommand may write. Gists, keys,
// local configuration and authentication hold no repository object.
const readOnly: Record<string, RegExp> = {
  pr: /^(?:view|list|status|diff|checks|checkout)$/,
  issue: /^(?:view|list|status)$/,
  label: /^list$/,
  repo: /^(?:view|list|clone)$/,
  run: /^(?:view|list|watch|download)$/,
  workflow: /^(?:view|list)$/,
  release: /^(?:view|list|download)$/,
  cache: /^list$/,
  ruleset: /^(?:view|list|check)$/,
  secret: /^list$/,
  variable: /^(?:list|get)$/,
  search: /^/,
  browse: /^/,
  status: /^/,
  auth: /^/,
  config: /^/,
  alias: /^/,
  extension: /^/,
  completion: /^/,
  help: /^/,
  version: /^/,
  gist: /^/,
  "ssh-key": /^/,
  "gpg-key": /^/,
};

// gh 2.98's flags that take no value, by subcommand, as `gh <group> <verb> --help` lists them.
// Every other flag takes a value, so a flag's value is never read as the object it writes.
const commentFlags = [
  "--create-if-none",
  "--delete-last",
  "--edit-last",
  "-e",
  "--editor",
  "-w",
  "--web",
  "--yes",
];
const valuelessFlags: Record<string, readonly string[]> = {
  "pr close": ["-d", "--delete-branch"],
  "pr comment": commentFlags,
  "pr edit": ["--remove-milestone"],
  "pr merge": [
    "--admin",
    "--auto",
    "-d",
    "--delete-branch",
    "--disable-auto",
    "-m",
    "--merge",
    "-r",
    "--rebase",
    "-s",
    "--squash",
  ],
  "pr ready": ["--undo"],
  "pr review": ["-a", "--approve", "-c", "--comment", "-r", "--request-changes"],
  "pr revert": ["-d", "--draft"],
  "pr update-branch": ["--rebase"],
  "issue comment": commentFlags,
  "issue delete": ["--yes"],
  "issue develop": ["-c", "--checkout", "-l", "--list"],
  "issue edit": ["--remove-milestone", "--remove-parent", "--remove-type"],
  "label delete": ["--yes"],
};
// Flags whose values name further issues or pull requests that the write changes.
const relationFlags =
  /^--(?:(?:add|remove)-(?:blocked-by|blocking|sub-issue)|parent|duplicate-of)$/;

/** A gh subcommand's words after its verb: each option with its value, and the positional
 * arguments. `unresolved` where an expanded word stands where a flag or an argument does: it may
 * be either, or several words. */
function ghArguments(subcommand: string, words: readonly string[]) {
  const valueless = new Set([
    "--help",
    ...(Object.hasOwn(valuelessFlags, subcommand) ? (valuelessFlags[subcommand] ?? []) : []),
  ]);
  const options: [string, string | undefined][] = [];
  const positionals: string[] = [];
  let unresolved = false;
  for (let at = 0; at < words.length; at++) {
    const word = words[at] ?? "";
    if (word === "--") {
      positionals.push(...words.slice(at + 1));
      break;
    }
    if (uncertain(word) && !/^-[^\0\ufffd]/.test(word)) unresolved = true;
    const long = /^(--[^=]+)=([\s\S]*)$/.exec(word);
    if (long?.[1]) options.push([long[1], long[2]]);
    else if (word.startsWith("--"))
      options.push([word, valueless.has(word) ? undefined : words[++at]]);
    else if (/^-[^-]/.test(word)) {
      // Short flags in one word: each that takes no value, then one that takes the rest of the
      // word or the next word.
      for (let letter = 1; letter < word.length; letter++) {
        const flag = `-${word[letter]}`;
        if (valueless.has(flag)) {
          options.push([flag, undefined]);
          continue;
        }
        const rest = word.slice(letter + 1);
        options.push([flag, rest ? rest.replace(/^=/, "") : words[++at]]);
        break;
      }
    } else positionals.push(word);
  }
  return { options, positionals, unresolved: unresolved || positionals.some(uncertain) };
}

/** The pull request or issue a number or URL names; a number names one of `repo`. */
function pullNamed(value: string, repo: string | undefined): ReadObject | undefined {
  const url = /^https:\/\/github\.com\/([^/]+\/[^/]+)\/(?:pull|issues)\/(\d+)(?:[/?#]|$)/.exec(
    value
  );
  if (url?.[1] && url[2]) return pullObject(url[1], url[2]);
  return /^\d+$/.test(value) ? { repository: repo, kind: "pull", id: value } : undefined;
}

function ghTargets(argv: string[]): ReadObject[] {
  const api = githubApiRequest(argv);
  if (api) return apiTargets(api.endpoint, api.method, api.input ? undefined : ghFieldBody(api));
  const [, group, verb] = argv;
  if (group === undefined || group.startsWith("-")) return [];
  const { options, positionals, unresolved } = ghArguments(`${group} ${verb}`, argv.slice(3));
  const repo = repositoryName(
    options.findLast(([name]) => name === "--repo" || name === "-R")?.[1]
  );
  if (uncertain(group) || uncertain(verb)) return [everything(repo)];
  if (Object.hasOwn(readOnly, group) && readOnly[group]?.test(verb ?? "")) return [];
  if (verb === "create" || (group === "label" && verb === "clone")) return [lists(repo)];
  const [first] = positionals;
  if (group === "label")
    return [
      { repository: repo, kind: "label", ...(!unresolved && first !== undefined && { id: first }) },
    ];
  if (group !== "pr" && group !== "issue") return [everything(repo)];
  // Where no number or URL names the object, or a word may be either, gh may take the current
  // branch's pull request, or any other: any of the repository's.
  const anyPull: ReadObject = { repository: repo, kind: "pull" };
  const edits = group === "issue" && verb === "edit";
  const transfer = group === "issue" && verb === "transfer";
  const objects = edits ? positionals : positionals.slice(0, 1);
  const extra = positionals.length - objects.length - (transfer ? 1 : 0);
  const targets =
    unresolved || !objects.length || extra > 0
      ? [anyPull]
      : objects.map((value) => pullNamed(value, repo) ?? anyPull);
  for (const [name, value] of options)
    if (relationFlags.test(name))
      for (const part of (value ?? "").split(","))
        targets.push((!uncertain(part) && pullNamed(part.trim(), repo)) || anyPull);
  // A transferred issue is a new one of its destination.
  if (transfer) targets.push(lists(repositoryName(positionals[1])));
  return targets;
}

function urlTargets(url: URL, method: string, body?: Record<string, unknown>): ReadObject[] {
  if (url.hostname === "api.github.com")
    return apiTargets(
      url.pathname === "/graphql" ? "graphql" : `${url.pathname}${url.search}`,
      method,
      body
    );
  if (url.hostname !== "github.com") return [];
  if (url.pathname === "/_graphql") return apiTargets("graphql", method, body);
  if (!mutable(method)) return [];
  const pull = /^\/([^/]+\/[^/]+)\/(?:pull|issues)\/(\d+)(?:\/|$)/.exec(url.pathname);
  return pull?.[1] && pull[2] ? [pullObject(pull[1], pull[2])] : [unknown];
}

/** curl, wget and HTTPie requests: the method their flags give, the URL and an inline JSON body. */
function httpTargets(program: string, argv: string[]): ReadObject[] {
  const httpie = program === "http" || program === "https";
  let method: string | undefined;
  let data: string | undefined;
  let url: string | undefined;
  for (let at = 1; at < argv.length; at++) {
    const word = argv[at] ?? "";
    if (/^(?:-X|--request|--method)$/.test(word)) method = argv[++at];
    else if (/^(?:-X|--request=|--method=).+/.test(word))
      method = word.replace(/^(?:-X|--request=|--method=)/, "");
    else if (
      /^(?:-d|--data|--data-raw|--data-binary|--data-urlencode|--json|--post-data|--body-data)$/.test(
        word
      )
    ) {
      data = argv[++at];
      method ??= "POST";
    } else if (
      /^(?:-d|--data(?:-raw|-binary|-urlencode)?=|--json=|--post-data=|--body-data=).+/.test(word)
    ) {
      data = word.replace(/^(?:-d|--[^=]+=)/, "");
      method ??= "POST";
    } else if (/^(?:-F|--form|--post-file|--body-file|-T|--upload-file)$/.test(word)) {
      at++;
      method ??= "POST";
    } else if (word === "-G" || word === "--get") method = "GET";
    else if (word === "-I" || word === "--head") method = "HEAD";
    else if (httpie && /^(?:GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS)$/.test(word)) method = word;
    else if (/^(?:https?:\/\/|api\.github\.com\/|github\.com\/)/.test(word) || uncertain(word))
      url ??= word;
    else if (httpie && /^[\w[\].-]+:?=/.test(word)) method ??= "POST";
  }
  if (!mutable(method ?? "GET")) return [];
  const parsed =
    url && !uncertain(url) && URL.parse(url.startsWith("http") ? url : `https://${url}`);
  if (!parsed) return [unknown];
  let body: Record<string, unknown> | undefined;
  try {
    const value: unknown = data === undefined ? undefined : JSON.parse(data);
    if (object(value)) body = value;
  } catch {
    // A file or expanded body is not reconstructed; the operation is then unknown.
  }
  return urlTargets(parsed, method ?? "POST", body);
}

function programTargets(program: string, argv: string[]): ReadObject[] {
  if (program === "gh") return ghTargets(["gh", ...argv.slice(1)]);
  if (program === "git" || program === "jj") {
    let at = 1;
    while (argv[at]?.startsWith("-")) {
      const flag = argv[at++] ?? "";
      if (["-C", "-c", "--git-dir", "--work-tree", "-R", "--repository"].includes(flag)) at++;
    }
    const push =
      (program === "git" && argv[at] === "push") ||
      (program === "jj" && argv[at] === "git" && argv[at + 1] === "push");
    if (!push || argv.includes("--dry-run") || argv.includes("-n")) return [];
    // A named remote's URL is not recorded: the push may reach any repository.
    const remote = argv
      .filter((word) => /^(?:https?:\/\/|ssh:\/\/git@|git@)github\.com[:/]/.test(word))
      .map(repositoryName)
      .find((repo) => repo !== undefined);
    return [everything(remote)];
  }
  return httpTargets(program, argv);
}

/** The replacement string of an `xargs` invocation, where it names one. */
function xargsReplace(options: readonly string[]) {
  for (let at = 0; at < options.length; at++) {
    const option = options[at] ?? "";
    if (option === "-I") return options[at + 1];
    if (option.startsWith("-I")) return option.slice(2);
    if (option === "-i" || option === "--replace") return "{}";
    if (option.startsWith("--replace=")) return option.slice(10);
  }
  return undefined;
}

/** The objects one command may change. An expanded program, opaque text, or GitHub-capable
 * inline code of an interpreter may change anything; a wrapper's later GitHub program is read as
 * that program, with each word `xargs` supplies unknown. */
function runTargets(run: ShellRun): ReadObject[] {
  if ("opaque" in run) return [unknown];
  const { argv, input } = run;
  const [program] = argv;
  if (program === undefined) return [];
  if (uncertain(program)) return [unknown];
  const name = basename(program);
  if (githubPrograms.test(name)) return programTargets(name, argv);
  if (INERT_PROGRAM.test(name)) return [];
  if (interpreters.test(name)) {
    // Code given inline (`python -c`, `node -e`, `deno eval`, …) or read from a here-document.
    const flag = argv.findIndex(
      (word, at) =>
        /^(?:-c|-e|-E|-p|-r|--eval|--print)$/.test(word) || (at === 1 && word === "eval")
    );
    const inline = flag > 0 ? (argv[flag + 1] ?? "") : undefined;
    const capable =
      (inline !== undefined && (uncertain(inline) || githubCapable.test(inline))) ||
      input.some((text) => githubCapable.test(text));
    return capable ? [unknown] : [];
  }
  for (let at = 1; at < argv.length; at++) {
    const word = argv[at] ?? "";
    if (uncertain(word)) continue;
    const inner = basename(word);
    if (!githubPrograms.test(inner) && !interpreters.test(inner)) continue;
    let rest = argv.slice(at);
    if (name === "xargs") {
      const replace = xargsReplace(argv.slice(1, at));
      rest =
        replace === undefined
          ? [...rest, "\0"]
          : rest.map((part) => (replace && part.includes(replace) ? "\0" : part));
    }
    return runTargets({ argv: rest, input });
  }
  return [];
}

const projected = (argv: readonly string[]) =>
  argv.some((arg) => /^(?:--(?:jq|template)\b|-[qt])/.test(arg));

/** The objects a recorded call may have changed, or undefined where it changed none. A recorded
 * write is GitHub-reaching text in the call itself: a command, a URL request, a GitHub tool or an
 * inline-code cell. A call whose target or outcome is unknown stays a possible write; only a lone
 * `gh api` or URL request whose recorded result is GitHub's 401 or 403 is a refusal, and a CLI
 * failure, timeout, pruned or background result proves nothing. What a script or program run by
 * file does inside, and activity no session recorded, is not recorded text. */
export function recordedWrite(candidate: WriteCandidate): RecordedWrite | undefined {
  if (candidate.truncated || !candidate.arguments) return { source: candidate, targets: [unknown] };
  const args = candidate.arguments;
  let targets: ReadObject[] = [];
  let lone = false;
  if (typeof args.command === "string") {
    const all = [...shellRuns(scanShell(args.command), false)];
    for (const run of all) targets.push(...runTargets(run));
    const [only] = all;
    lone =
      all.length === 1 &&
      only !== undefined &&
      "argv" in only &&
      !!githubApiRequest(only.argv) &&
      !projected(only.argv);
  } else if (typeof args.url === "string") {
    const method = typeof args.method === "string" ? args.method : "GET";
    const parsed = URL.parse(args.url);
    targets = parsed
      ? urlTargets(parsed, method, object(args.body) ? args.body : undefined)
      : mutable(method)
        ? [unknown]
        : [];
    lone = true;
  } else if (typeof args.code === "string") {
    // Inline code is not interpreted.
    if (githubCapable.test(args.code)) targets = [unknown];
  } else if (/github/i.test(candidate.tool)) {
    if (typeof args.query === "string") {
      const operation = graphqlBody(args);
      targets =
        operation?.kind === "query"
          ? []
          : operation?.kind === "mutation"
            ? graphTargets(operation.fields)
            : [unknown];
    } else if (
      !/(?:^|[_./:-])(?:get|list|search|read|fetch)(?:[_./:-]|[A-Z]|$)/.test(candidate.tool)
    ) {
      const repo =
        typeof args.owner === "string" && typeof args.repo === "string"
          ? repositoryName(`${args.owner}/${args.repo}`)
          : undefined;
      const id = args.pull_number ?? args.issue_number;
      targets = [
        typeof id === "number" || typeof id === "string"
          ? { repository: repo, kind: "pull", id: String(id) }
          : everything(repo),
      ];
    }
  }
  if (!targets.length) return undefined;
  const refused =
    lone &&
    candidate.failed &&
    !candidate.pruned &&
    /^(?:gh:.*\(HTTP 40[13]\)|HTTP\/\S+ 40[13]\b)/m.test(candidate.output ?? "");
  return refused ? undefined : { source: candidate, targets };
}

/** Whether a write to `target` may have changed what a read observed of `read`. A write to a pull
 * request reaches its reviews, comments, threads and labels; a new object reaches the
 * repository's lists; an immutable object never changes. */
export function couldWrite(
  target: ReadObject,
  read: ReadObject,
  knownNodes: ReadonlyMap<string, ReadObject>
): boolean {
  if (read.immutable) return false;
  if (target.node && target.node === read.node) return true;
  const written = (target.node && knownNodes.get(target.node)) || target;
  if (written.repository && read.repository && written.repository !== read.repository) return false;
  if (written.kind === "unknown" || written.kind === "repository-tree") return true;
  if (written.kind === "pull" && child(read.kind))
    return !read.parent || couldWrite(written, read.parent, knownNodes);
  if (written.kind === "endpoint" && read.kind === "repository") return true;
  if (written.kind !== read.kind) return false;
  if (written.node) return !read.node;
  return written.id === undefined || read.id === undefined || written.id === read.id;
}
