import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";

export const MESSAGES = "packages/envoy/internal/lint/textreaders/messages.txt";

export const CASES = "packages/envoy/internal/lint/textreaders/testdata/cases.txt";

export const SHARED_READERS = [
  "packages/dispatch/e2e/acceptance/dispatch-lines.jq",
  "packages/dispatch/scripts/dispatch-log-line.ts",
  "scripts/e2e/lib/dispatch-log-line.test.ts",
  "scripts/e2e/lib/dispatch-log-line.ts",
  "scripts/e2e/lib/dispatch-request-lines.jq",
  "scripts/e2e/lib/dispatch-request-lines.test.ts",
  "scripts/e2e/lib/dispatch_log_line.py",
  "scripts/e2e/lib/test_dispatch_log_line.py",
];

const OWN_FILES = ["scripts/text-readers.test.ts", "scripts/text-readers.ts"];

export const FIXTURE_DIRECTORIES = ["testdata", "fixtures", "*.fixture"];

function isFixtureDirectory(name: string): boolean {
  return FIXTURE_DIRECTORIES.some((directory) =>
    directory.startsWith("*") ? name.endsWith(directory.slice(1)) : name === directory
  );
}

export const HISTORY_DIRECTORIES = ["docs/plans/", "docs/solutions/", "docs/superpowers/"];
export const HISTORY_NAMES = ["CHANGELOG.md", ".changes"];

function isHistory(path: string): boolean {
  return (
    HISTORY_DIRECTORIES.some((directory) => path.startsWith(directory)) ||
    path.split("/").some((name) => HISTORY_NAMES.includes(name))
  );
}

function passedOver(path: string): boolean {
  return isHistory(path) || SHARED_READERS.includes(path) || OWN_FILES.includes(path);
}

export function isTestFile(path: string): boolean {
  const name = path.slice(path.lastIndexOf("/") + 1);
  return (
    /\.(?:test|spec)\.[^.]+$/.test(name) ||
    /_test\.(?:go|py|sh)$/.test(name) ||
    /^test_.*\.py$/.test(name) ||
    path.split("/").includes("__tests__")
  );
}

export const CLASSES = {
  changesWithTheFormat: 1,
  olderBuilds: 2,
  ownLogger: 3,
} as const;

export interface Entry {
  class: (typeof CLASSES)[keyof typeof CLASSES];
  evidence: string;
  reads: number;
}

const MAIN_WORKFLOW_PRODUCTION_READS: Entry = {
  class: CLASSES.changesWithTheFormat,
  evidence:
    "main added it after 5b70d2ad1add: the file is not in 5b70d2ad1add's tree, and git log -S of the text names faa1c4d6d5, taking work into a running workflow (#11988), which git merge-base --is-ancestor finds on origin/main",
  reads: 1,
};

const MAIN_DELIVERY_INTENTS_READS: Entry = {
  class: CLASSES.changesWithTheFormat,
  evidence:
    "main restored it after a159b46f: the file is not in a159b46f's tree, and git log of the file names 93359eb4d71433069f7bce0c8d0f6a94b56d980e, restore the delivery-intents end-to-end proof (#13786), which is an ancestor of pinned main a057097bed66438325c4e9991dcf11f8adb06c8d; the driver and its shell and guide read the same access-line timing fields",
  reads: 1,
};

const ROLE_HOLDER_FIXTURE: Entry = {
  class: CLASSES.ownLogger,
  evidence:
    "fragments of a row of the role-holder proof's reader over its captured fixtures, testdata/scratch-dispatch-lines/text.stderr and json.stderr, which the test changes into a line the reader refuses, and whose JSON row follows it: the parser's text fixture",
  reads: 1,
};

const MAIN_ISSUE_LIST_LOAD_TEST_READS: Entry = {
  class: CLASSES.changesWithTheFormat,
  evidence:
    "main added it after a159b46f: git log -S of the text over a159b46f..1a701dfbe2 names bd6b125e9f, the issue list within its read limits at ten times (#6938), which git merge-base --is-ancestor finds on origin/main",
  reads: 1,
};

const MAIN_CREDENTIAL_PROOF_READS: Entry = {
  class: CLASSES.changesWithTheFormat,
  evidence:
    "main added it after a159b46f: the file is not in a159b46f's tree, and git log of the file names 0c906951da, repair credential proof inputs and live coverage (#14259), which git merge-base --is-ancestor finds on origin/main",
  reads: 1,
};

export const TEXT_READERS: Record<string, Record<string, Entry>> = {
  "packages/daemon/internal/daemon/composed_workflows_obsolete_holds_way_back_live_test.go": {
    "route=/api/v1/whoami": {
      class: CLASSES.olderBuilds,
      evidence:
        "the test reads the log of the pinned predecessor's server: it sets board.binary to the build under LEGION_E2E_COMPOSED_PREDECESSOR_DRIVER before it starts it, and that release writes text lines",
      reads: 1,
    },
  },
  "packages/daemon/internal/daemon/role_holders_real_sessions_live_test.go": {
    'msg="dispatch: request"': ROLE_HOLDER_FIXTURE,
    'msg="dispatch: requested"': ROLE_HOLDER_FIXTURE,
    "status=200": ROLE_HOLDER_FIXTURE,
    "status=notastatus": ROLE_HOLDER_FIXTURE,
  },
  "packages/dispatch/e2e/acceptance/lib.sh": {
    'textPayload:"msg=\\"dispatch: request\\""': {
      class: CLASSES.olderBuilds,
      evidence:
        "access_term, the Logging filter term of the production acceptance drivers' reads of Dispatch's access log in production's container logs, whose older builds wrote text lines; it names the Cloud form beside the text form",
      reads: 1,
    },
  },
  "packages/dispatch/e2e/acceptance/model-aid-timing.sh": {
    'textPayload:"msg=\\"dispatch: model aid run\\""': {
      class: CLASSES.olderBuilds,
      evidence:
        "record_read's Logging filter of the model aid's run records in production's container logs, whose older builds wrote text lines; it names the Cloud form beside the text form",
      reads: 1,
    },
  },
  "packages/dispatch/scripts/expert-path/expert-path-sources.ts": {
    'textPayload:"msg=\\\\"dispatch: request\\\\""': {
      class: CLASSES.olderBuilds,
      evidence:
        "accessFilter, the Logging filter of the expert path's read of the request lines in production's container logs, whose older builds wrote text lines; it names the Cloud form beside the text form",
      reads: 1,
    },
  },
  "packages/dispatch/e2e/tools/reference/prof.py": {
    'msg="dispatch: request" method=(\\S+) route=(\\S+) .*? status=(\\d+)': {
      class: CLASSES.olderBuilds,
      evidence:
        "it reads the captured request lines of the reference run's build, kept as written so the port can be checked against them; packages/dispatch/e2e/README.md says the reference scripts read the request line in slog's text form alone, as that build wrote it, while lane-cost.ts reads both forms",
      reads: 1,
    },
  },
  "packages/envoy/infra/aws/rendering/metricfilters.go": {
    "m=%^msg=.dispatch:$%": {
      class: CLASSES.olderBuilds,
      evidence:
        "a CloudWatch metric filter over the log group of builds that write text lines; its JSON twin beside it (nested-pool-acquire-json-filter) reads the Cloud form",
      reads: 1,
    },
    "m=%^msg=.envoy$%": {
      class: CLASSES.olderBuilds,
      evidence:
        "the stream-subject-dropped CloudWatch metric filter over the log group of builds that write text lines, whose words read the bus's envoy nats line",
      reads: 1,
    },
  },
  "packages/envoy/loadtest/README.md": {
    'msg="dispatch: request"': { ...MAIN_ISSUE_LIST_LOAD_TEST_READS, reads: 3 },
    'msg=\\"dispatch: request\\"': MAIN_ISSUE_LIST_LOAD_TEST_READS,
  },
  "packages/envoy/loadtest/job/issue-list-run.sh": {
    'msg="dispatch: request"': MAIN_ISSUE_LIST_LOAD_TEST_READS,
    'msg=\\"dispatch: request\\"': { ...MAIN_ISSUE_LIST_LOAD_TEST_READS, reads: 5 },
    '\\" method=': MAIN_ISSUE_LIST_LOAD_TEST_READS,
    " method=GET ": MAIN_ISSUE_LIST_LOAD_TEST_READS,
    " route=/api/v1/issues ": MAIN_ISSUE_LIST_LOAD_TEST_READS,
    "path=/api/v1/issues/$kinds_": {
      class: CLASSES.ownLogger,
      evidence:
        "the script assigns the path of its own write to a shell variable, beside the method; it reads no line",
      reads: 2,
    },
  },
  "packages/envoy/loadtest/job/lists-run.sh": {
    'msg="dispatch: request"': MAIN_ISSUE_LIST_LOAD_TEST_READS,
    "route=\\/api\\/v1\\/agents": MAIN_ISSUE_LIST_LOAD_TEST_READS,
    "status=200": MAIN_ISSUE_LIST_LOAD_TEST_READS,
  },
  "packages/envoy/loadtest/open-docs-2026-11-30.json": {
    'textPayload:\\"route=/ws/doc/{room}\\"': {
      class: CLASSES.olderBuilds,
      evidence:
        "the record of the query that read a day's production log, which a build that wrote text lines wrote",
      reads: 1,
    },
  },
  "scripts/e2e/docs/c-server-production-route-p90.md": {
    'textPayload:"msg=\\"dispatch: request\\""': {
      class: CLASSES.olderBuilds,
      evidence:
        "the guide gives the terms of c-server-production-route-p90.py's gcloud logging read over production's container logs, whose older builds wrote text lines: a read command over production's logs that names both forms",
      reads: 1,
    },
    'textPayload:"method=<method> "': {
      class: CLASSES.olderBuilds,
      evidence:
        "the guide gives the method term of c-server-production-route-p90.py's gcloud logging read over production's container logs, whose older builds wrote text lines; each term names both forms",
      reads: 1,
    },
    'textPayload:"route=<route> "': {
      class: CLASSES.olderBuilds,
      evidence:
        "the guide gives the route term of c-server-production-route-p90.py's gcloud logging read over production's container logs, whose older builds wrote text lines; each term names both forms",
      reads: 1,
    },
  },
  "scripts/e2e/dispatch-compose-credential-live.py": {
    'msg="dispatch: listening"': MAIN_CREDENTIAL_PROOF_READS,
  },
  "scripts/e2e/dispatch-delivery-intents.sh": {
    'msg="dispatch: request"': MAIN_DELIVERY_INTENTS_READS,
  },
  "scripts/e2e/dispatch-delivery-intents.ts": {
    'msg="dispatch: request"': MAIN_DELIVERY_INTENTS_READS,
  },
  "scripts/e2e/docs/dispatch-delivery-intents.md": {
    'msg="dispatch: request"': MAIN_DELIVERY_INTENTS_READS,
  },
  "scripts/e2e/workflow-production-judge.ts": {
    "method=PATCH route=/api/v1/issues/{key} path=/api/v1/issues/": MAIN_WORKFLOW_PRODUCTION_READS,
  },
  "scripts/e2e/workflow-production.sh": {
    "method=PATCH route=/api/v1/issues/{key} path=/api/v1/issues/": MAIN_WORKFLOW_PRODUCTION_READS,
  },
};

const FULL_TIME = String.raw`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`;
const CAPTURED_STAMP = new RegExp(
  String.raw`(^\s*|['"\x60]|\\n)(time=(?:${FULL_TIME}|(\$\{[^}]*\})))(?=\s|$)`,
  "g"
);
const PATTERN_SYNTAX = /\\[sSdDwWbB.]|[.\])][*+?]|\[\^|\(\?|\([^()]*\|[^()]*\)|\$$/;
const PREFILTER_KEYS = ["msg=", "route=", "path=", "method=", "status="];
export const READ_KINDS = [
  ".sh",
  ".bash",
  ".py",
  ".ts",
  ".tsx",
  ".mts",
  ".cts",
  ".js",
  ".jsx",
  ".mjs",
  ".cjs",
  ".md",
  ".mdx",
  ".jq",
  ".json",
  ".yaml",
  ".yml",
];
export const READ_GO_ROOTS = ["packages/daemon/", "packages/envoy/infra/"];

function reads(path: string): boolean {
  return (
    !passedOver(path) &&
    (READ_KINDS.some((kind) => path.endsWith(kind)) ||
      (path.endsWith(".go") && READ_GO_ROOTS.some((root) => path.startsWith(root))))
  );
}

const SKIPPED_DIRECTORIES = [
  ".codegraph",
  ".git",
  ".jj",
  ".tsbuild",
  ".worktrees",
  "__pycache__",
  "node_modules",
];

export interface TextRead {
  path: string;
  line: number;
  at: number;
  text: string;
}

export interface StaleEntry {
  path: string;
  text: string;
  held: number;
}

export function serverMessages(text: string): string[] {
  return text
    .split("\n")
    .filter((line) => line !== "" && !line.startsWith("#"))
    .map((line) => {
      const [message, writers] = line.split("\t");
      if (!message || !writers?.trim())
        throw new Error(`${MESSAGES}: no message, a tab and its writers: ${line}`);
      return message;
    });
}

const ESCAPE = String.raw`\\(?:x\{[\dA-Fa-f]+\}|x[\dA-Fa-f]{2}|u[\dA-Fa-f]{4}|[0-7]{1,3}|[A-Za-z]|[^A-Za-z\d])`;
const KEY_AFTER = String.raw`^|${ESCAPE}|(?:${ESCAPE}|\W)(?:[+*]|\{\d+(?:,\d*)?\})\??|(?:${ESCAPE}|[.\])])\?`;
const MESSAGE_BEFORE = String.raw`(?:[\\"?.]|\((?:\?:)?|(?:[^|)"\\?.(][^|)"]*)?\|)*`;

function rawReadOf(messages: readonly string[]): RegExp {
  const quoted = messages.map((message) => message.replaceAll(/[.*+?^${}()|[\]\\]/g, "\\$&"));
  return new RegExp(`(?<=${KEY_AFTER}|[^.\\w])msg=${MESSAGE_BEFORE}(?:${quoted.join("|")})`, "g");
}

const ATTRIBUTE_START = String.raw`(?<=${KEY_AFTER}|[^-.\w{,\[+?&])`;
const ACCESS_ROOT = String.raw`\\*/(?:(?:api|ws|auth|debug)\\*/|(?:healthz|readyz|livez|metrics)(?![-\w])|(?=\\*['"\x60]|\s|\$(?![{(\w])|$))`;
const ACCESS_ROUTE = new RegExp(
  `${ATTRIBUTE_START}(?:(?:route|path)=${ACCESS_ROOT}|route=(?:unmatched|refused)(?![-\\w]))`,
  "g"
);
const ACCESS_ATTRIBUTE = new RegExp(`${ATTRIBUTE_START}(?:route|path|method|status)=(?![$%])`, "g");
const SHELL_KEYWORD = String.raw`(?:readonly|local|export|declare)(?:\s+-\w+)*\s+`;
const SHELL_STATEMENT = new RegExp(
  String.raw`(?:^\s*${SHELL_KEYWORD}|(?:;|&&|\|\|)\s*(?:${SHELL_KEYWORD})?)$`
);
const ACCESS_LINE = "dispatch: request";

function backslashesBefore(line: string, at: number): number {
  let count = 0;
  while (at - count > 0 && line[at - count - 1] === "\\") count++;
  return count;
}

function assignedInShell(line: string, at: number, shell: boolean): boolean {
  const before = line.slice(0, at);
  if (!SHELL_STATEMENT.test(before) && !(shell && before.trim() === "")) return false;
  let quote = "";
  for (let i = 0; i < at; i++) {
    const c = line[i];
    if (quote === "'") {
      if (c === "'") quote = "";
    } else if (c === "\\") {
      i++;
    } else if (quote === '"') {
      if (c === '"') quote = "";
    } else if (c === "'" || c === '"') {
      quote = c;
    }
  }
  return quote === "";
}

function capturedSpans(line: string): Array<[number, number]> {
  const spans: Array<[number, number]> = [];
  for (const match of line.matchAll(CAPTURED_STAMP)) {
    const opener = match[1] ?? "";
    if (match[3] !== undefined && opener !== "`") continue;
    const start = match.index + opener.length;
    let end = line.length;
    if (opener === "'" || opener === "`" || opener === '"') {
      const escapes = backslashesBefore(line, match.index);
      for (let at = start; at < line.length; at++) {
        if (line[at] === opener && backslashesBefore(line, at) === escapes) {
          end = at;
          break;
        }
      }
    }
    const rest = line.slice(start + (match[2]?.length ?? 0), end).trimEnd();
    if (!PATTERN_SYNTAX.test(rest)) spans.push([start, end]);
  }
  return spans;
}

export function rawTextReads(
  files: ReadonlyMap<string, string>,
  messages: readonly string[]
): TextRead[] {
  const rawRead = rawReadOf(messages);
  const reads: TextRead[] = [];
  for (const [path, text] of [...files].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))) {
    const fixture =
      path.endsWith(".stderr") || path.split("/").slice(0, -1).some(isFixtureDirectory);
    const analyzers =
      path.startsWith("packages/envoy/") &&
      !path.startsWith("packages/envoy/infra/") &&
      path.endsWith(".go");
    if (fixture || analyzers || passedOver(path)) continue;
    if (!PREFILTER_KEYS.some((key) => text.includes(key))) continue;
    const test = isTestFile(path);
    const name = path.slice(path.lastIndexOf("/") + 1);
    const shell = /\.(?:sh|bash)$/.test(name) || (!name.includes(".") && text.startsWith("#!"));
    text.split("\n").forEach((line, index) => {
      if (!PREFILTER_KEYS.some((key) => line.includes(key))) return;
      const spans = test ? capturedSpans(line) : [];
      const uncaptured = (at: number) => !spans.some(([start, end]) => start <= at && at < end);
      const keys = new Set<number>();
      const take = (pattern: RegExp, holds: (match: RegExpExecArray) => boolean = () => true) => {
        for (const match of line.matchAll(pattern)) {
          if (uncaptured(match.index) && holds(match)) keys.add(match.index);
        }
      };
      take(rawRead);
      take(CLOUDWATCH_WORDS, (match) => cloudWatchRead(match).search(rawRead) >= 0);
      take(ACCESS_ROUTE, (match) => !assignedInShell(line, match.index, shell));
      if (line.includes(ACCESS_LINE))
        take(ACCESS_ATTRIBUTE, (match) => !assignedInShell(line, match.index, shell));
      const indent = line.length - line.trimStart().length;
      for (const at of [...keys].sort((a, b) => a - b))
        reads.push({ path, line: index + 1, at: at - indent, text: line.trim() });
    });
  }
  return reads;
}

const CLOUDWATCH_WORDS = /(?<==%\^)msg=([^$%]*)\$%((?:,\s*w\d+=[^,\]\s]+)*)/g;

function cloudWatchRead(filter: RegExpExecArray): string {
  const [, first = "", rest = ""] = filter;
  const words = rest
    .split(",")
    .map((word) => word.trim().replace(/^w\d+=/, ""))
    .filter((word) => word !== "");
  return `msg=${[first.replace(/^\./, ""), ...words].join(" ").replace(/\*$/, "")}`;
}

export function staleMode(value: string | undefined): boolean {
  if (value === undefined || value === "") return false;
  if (value === "1") return true;
  throw new Error(
    `TEXT_READERS_STALE=${value}: set it to 1 to report each entry that admits no read, or leave it unset`
  );
}

export function judge(
  reads: readonly TextRead[],
  census: Record<string, Record<string, Entry>>,
  stale: boolean
): { unadmitted: TextRead[]; stale: StaleEntry[] } {
  const held = new Map<string, number>();
  const places = new Map<string, boolean>();
  const unadmitted = reads.filter((read) => {
    const entries = census[read.path] ?? {};
    let admitted = false;
    for (const [text, entry] of Object.entries(entries)) {
      for (
        let start = read.text.lastIndexOf(text, read.at);
        start >= 0 && read.at < start + text.length;
        start = start > 0 ? read.text.lastIndexOf(text, start - 1) : -1
      ) {
        const place = `${read.path}\0${read.line}\0${start}\0${text}`;
        let within = places.get(place);
        if (within === undefined) {
          const key = `${read.path}\0${text}`;
          const count = (held.get(key) ?? 0) + 1;
          held.set(key, count);
          within = count <= entry.reads;
          places.set(place, within);
        }
        admitted ||= within;
      }
    }
    return !admitted;
  });
  if (!stale) return { unadmitted, stale: [] };
  return {
    unadmitted,
    stale: Object.entries(census).flatMap(([path, texts]) =>
      Object.entries(texts)
        .map(([text, entry]) => ({ path, text, held: held.get(`${path}\0${text}`) ?? 0, entry }))
        .filter(({ held, entry }) => held < entry.reads)
        .map(({ path, text, held }) => ({ path, text, held }))
    ),
  };
}

export function treeFiles(root: string): Map<string, string> {
  const files = new Map<string, string>();
  const walk = (directory: string) => {
    for (const entry of readdirSync(join(root, directory), { withFileTypes: true })) {
      const path = directory === "" ? entry.name : `${directory}/${entry.name}`;
      const status = entry.isSymbolicLink()
        ? statSync(join(root, path), { throwIfNoEntry: false })
        : entry;
      if (status?.isDirectory()) {
        if (!SKIPPED_DIRECTORIES.includes(entry.name) && !isFixtureDirectory(entry.name))
          walk(path);
        continue;
      }
      const script = !entry.name.includes(".");
      if (!status?.isFile() || !(script ? !passedOver(path) : reads(path))) continue;
      const bytes = readFileSync(join(root, path));
      if (bytes.includes(0) || (script && !bytes.subarray(0, 2).equals(Buffer.from("#!"))))
        continue;
      files.set(path, bytes.toString("utf8"));
    }
  };
  walk("");
  return files;
}
