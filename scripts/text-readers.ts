// The rule that refuses a raw read of the Dispatch server's text form outside the shared readers,
// over every file of the repository but the Go files of packages/envoy's module, which the code-rule
// analyzer textreaders holds to the same rule (packages/envoy/internal/lint/textreaders): the
// daemon's Go files, packages/envoy/infra's Go module, the tests in other languages, the scripts and
// the documents.
//
// A raw read is a line that holds msg= (not as a member of another name, so jsonPayload.msg= is
// none), any run of quotes, backslashes and question marks, and one of the server's messages, each
// a line of the analyzer's messages.txt; or that reads the access line by its text attributes
// (route=, path=, method=, status=, below): slog's text form, which the server writes, read by hand.
// A bare level=WARN is none, since the daemon's own lines hold it too. The shared readers take every
// form the server and its writers write, so a reader that goes through them, or that names the Cloud
// form beside the text form, reads whatever form a build writes.
//
// Two kinds of line read no build's output, and the rule passes over them as it does fixtures: a
// captured line, whose time= stamp comes before the match, which a test feeds a reader as its input;
// and history (docs/plans, docs/solutions, docs/superpowers, the changelogs and their fragments),
// which says what was true when it was written and which no role rewrites.
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";

/** The census of the server's messages, which the analyzer embeds and this rule reads. */
export const MESSAGES = "packages/envoy/internal/lint/textreaders/messages.txt";

/**
 * The shared readers, each of which reads every form, so a pattern of the text form in one is a
 * branch of that reading.
 */
export const SHARED_READERS = [
  "packages/dispatch/e2e/acceptance/dispatch-lines.jq",
  "packages/dispatch/e2e/acceptance/dispatch-request-lines.jq",
  "packages/dispatch/scripts/dispatch-log-line.ts",
  "scripts/e2e/lib/dispatch-log-line.ts",
  "scripts/e2e/lib/dispatch_log_line.py",
];

/** This rule's own files, which hold the reads its census admits and the rows of its test. */
const OWN_FILES = ["scripts/text-readers.test.ts", "scripts/text-readers.ts"];

/**
 * History, which says what was true when it was written and which no role rewrites, so a line of it
 * reads no build's output: the directories AGENTS.md names, and the changelogs and their fragments.
 */
function isHistory(path: string): boolean {
  return (
    ["docs/plans/", "docs/solutions/", "docs/superpowers/"].some((directory) =>
      path.startsWith(directory)
    ) ||
    path.endsWith("CHANGELOG.md") ||
    path.split("/").includes(".changes")
  );
}

/** The kinds of entry of the census, by why a raw read stays. */
export const CLASSES = {
  /**
   * A read that changes in the change that makes the server write the Cloud form: a reader of
   * outbox_scratch_dispatch_test.go, one that main added after a159b46f, or a writer test that
   * asserts the text form.
   */
  changesWithTheFormat: 1,
  /** A reader of older builds' logs, which hold text lines. */
  olderBuilds: 2,
  /** A test's read of a logger it builds itself, which writes the form the test chose, or a parser's text fixtures. */
  ownLogger: 3,
} as const;

/** Why one raw read stays: its class, and the evidence of it, which is prose nothing reads. */
export interface Entry {
  class: (typeof CLASSES)[keyof typeof CLASSES];
  evidence: string;
}

const OUTBOX_SCRATCH_DISPATCH: Entry = {
  class: CLASSES.changesWithTheFormat,
  evidence:
    "a read of packages/daemon/internal/daemon/outbox_scratch_dispatch_test.go, whose readers of the scratch server's lines change with the server's format",
};

const MAIN_CI_RECONCILE_READS: Entry = {
  class: CLASSES.changesWithTheFormat,
  evidence:
    "main added it after a159b46f: the file is not in a159b46f's tree, and git log -S of the text over a159b46f..5b70d2ad1add names 5113e51501 (2026-12-22, the CI reconcile stamps a head whose own read shows late), which git merge-base --is-ancestor finds on origin/main",
};

const SENDER_CHECK_FIXTURE: Entry = {
  class: CLASSES.ownLogger,
  evidence:
    "a row of dispatchLogRefusals' test, a line the test writes and feeds the parser: the parser's text fixture",
};

/**
 * The census of the raw reads the rule admits: each file, by its path from the repository root, and
 * the text of each read it admits there, with its class and evidence. A read is admitted where its
 * line holds the text. An entry whose text no read of its file holds is reported, as a read no
 * entry admits is: whoever converts a read takes its entry out.
 */
export const TEXT_READERS: Record<string, Record<string, Entry>> = {
  "packages/daemon/internal/daemon/outbox_scratch_dispatch_test.go": {
    'msg="dispatch: listening" addr=127.0.0.1:%d': OUTBOX_SCRATCH_DISPATCH,
    'msg="dispatch: request"': OUTBOX_SCRATCH_DISPATCH,
  },
  "packages/daemon/internal/daemon/role_holders_real_sessions_live_test.go": {
    'msg="dispatch: request"': {
      class: CLASSES.ownLogger,
      evidence:
        "a row of the role-holder proof's reader over its captured fixtures, testdata/scratch-dispatch-lines/text.stderr and json.stderr, whose JSON row follows it: the parser's text fixture",
    },
  },
  "packages/dispatch/e2e/__tests__/harness-control.test.ts": {
    'console.error(\\`msg="dispatch: listening" addr=127.0.0.1:': {
      class: CLASSES.ownLogger,
      evidence:
        "the stand-in server the test writes prints this line, and the test reads only its own stand-in's output",
    },
    'printedPort(/msg="dispatch: listening" addr=': {
      class: CLASSES.ownLogger,
      evidence: "the harness's read of the test's own stand-in server, which prints the text line",
    },
  },
  "packages/dispatch/e2e/acceptance/ci-reconcile-reads.sh": {
    'msg="ci reconcile pass"': MAIN_CI_RECONCILE_READS,
    'msg="ci reconcile reads a head again later': MAIN_CI_RECONCILE_READS,
    'msg=\\"ci reconcile repaired a head\'s CI record\\"': MAIN_CI_RECONCILE_READS,
    'msg="ci reconcile stamped a head from its read"': MAIN_CI_RECONCILE_READS,
  },
  "packages/dispatch/e2e/acceptance/writes-production.test.sh": {
    'level=INFO msg=\\\\\\"dispatch: request\\\\\\" method=POST route=%s': {
      class: CLASSES.ownLogger,
      evidence:
        "a log entry the test writes in the text form and feeds the reader under test: its text fixture",
    },
    '--arg text \'level=INFO msg="dispatch: request" method=POST route=/api/v1/asks/{id}/answer': {
      class: CLASSES.ownLogger,
      evidence:
        "a log entry the test writes in the text form and feeds the reader under test: its text fixture",
    },
  },
  "scripts/e2e/lib/live-conversation-sender-check.test.ts": {
    'level=INFO msg="dispatch: request" method=GET route=': SENDER_CHECK_FIXTURE,
    'level=INFO msg="dispatch: request" method=POST route=': SENDER_CHECK_FIXTURE,
    'msg="dispatch: agent stream relay failed"': SENDER_CHECK_FIXTURE,
    'msg="dispatch: block index"': SENDER_CHECK_FIXTURE,
    'msg="dispatch: health probe failed"': SENDER_CHECK_FIXTURE,
    'msg="dispatch: refused a message frame"': SENDER_CHECK_FIXTURE,
    'msg="dispatch: using test/local header identity"': SENDER_CHECK_FIXTURE,
  },
  "packages/dispatch/e2e/tools/reference/prof.py": {
    'msg="dispatch: request" method=(\\S+) route=(\\S+)': {
      class: CLASSES.olderBuilds,
      evidence:
        "it reads the captured request lines of run 50040966273's build, kept as written so the port can be checked against it; packages/dispatch/e2e/README.md: \"The reference scripts read the request line in slog's text form alone, as run 50040966273's build wrote it, while `lane-cost.ts` reads both forms.\"",
    },
  },
  "packages/envoy/infra/aws/dispatch_alarms_test.go": {
    '`msg="envoy nats`: `msg="envoy`, then `nats`.': {
      class: CLASSES.olderBuilds,
      evidence:
        "the CloudWatch filters' test, which says how CloudWatch splits a text line that the filters' text patterns (dispatch_service.go, this class) match",
    },
  },
  "packages/envoy/infra/aws/dispatch_service.go": {
    "m=%^msg=.dispatch:$%": {
      class: CLASSES.olderBuilds,
      evidence:
        "a CloudWatch metric filter over the log group of builds that write text lines; its JSON twin beside it (nested-pool-acquire-json-filter) reads the Cloud form",
    },
  },
  "scripts/e2e/lib/dispatch-log-line.test.ts": {
    'line.includes("route=/api/v1/issues/{key}/results")': {
      class: CLASSES.ownLogger,
      evidence:
        "the shared reader's test picks its text fixture's row by its route: the parser's text fixture",
    },
  },
  "scripts/e2e/lib/test_dispatch_log_line.py": {
    '"route=/api/v1/issues/{key}/results" in line': {
      class: CLASSES.ownLogger,
      evidence:
        "the shared reader's test picks its text fixture's row by its route: the parser's text fixture",
    },
  },
};

/**
 * The Cloud form, named beside the text form by a read of both forms or a document of both: its
 * message member, in a log entry or a line, or one of the access line's members in a log entry.
 */
const CLOUD_FORM = /jsonPayload\.(?:message|method|route|path|status)\b|\\*"message\\*"\s*:/;
/** A captured line's stamp: what comes before the level and the message of a line, not of a read. */
const CAPTURED_STAMP = /time=[0-9%$]/;
/** A shell's assignment of a route or a path to a variable, which names no line and reads none. */
const SHELL_ASSIGNMENT = /^\s*(?:(?:readonly|local|export|declare)\s+)?$/;
/** The keys a raw read holds, one of which a line must hold before any pattern runs on it. */
const PREFILTER_KEYS = ["msg=", "route=", "path=", "method=", "status="];
/**
 * The files the rule reads: a script, a test or a document by its extension, and the Go of the
 * daemon and of packages/envoy/infra. These are the kinds and roots of text_reader_files.bzl, the
 * test's data under Bazel: change both together, so a kind left out is left out in both.
 */
const READ_KINDS = [
  ".sh",
  ".bash",
  ".py",
  ".ts",
  ".tsx",
  ".mts",
  ".cts",
  ".js",
  ".mjs",
  ".cjs",
  ".md",
  ".mdx",
  ".jq",
];
const READ_GO_ROOTS = ["packages/daemon/", "packages/envoy/infra/"];

function reads(path: string): boolean {
  return (
    READ_KINDS.some((kind) => path.endsWith(kind)) ||
    (path.endsWith(".go") && READ_GO_ROOTS.some((root) => path.startsWith(root)))
  );
}

/** Directories that hold no file the repository tracks: version control, installs and builds. */
const SKIPPED_DIRECTORIES = [
  ".codegraph",
  ".git",
  ".jj",
  ".tsbuild",
  ".worktrees",
  "__pycache__",
  "node_modules",
];

/** One line that reads the server's text form raw. */
export interface TextRead {
  path: string;
  line: number;
  text: string;
}

/** An entry of a census whose text no read of its file holds. */
export interface StaleEntry {
  path: string;
  text: string;
}

/**
 * The messages of messages.txt's text: of each line that is not a comment, the message before its
 * tab, whose writers follow it.
 */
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

/** The pattern of a raw read of one of `messages`, as the analyzer builds it. */
function rawReadOf(messages: readonly string[]): RegExp {
  const quoted = messages.map((message) => message.replaceAll(/[.*+?^${}()|[\]\\]/g, "\\$&"));
  return new RegExp(`(?:^|[^.\\w])msg=[\\\\"?.]*(?:${quoted.join("|")})`, "g");
}

/**
 * The start of an attribute of the access line: not after -, ., a word character, {, a comma, [ or
 * +, where the same key is a flag (--method=), a JSON member (jsonPayload.route=), a metric's label
 * ({method=) or a query parameter, none of them the text line's.
 */
const ATTRIBUTE_START = String.raw`(?:^|[^-.\w{,\[+])`;
/**
 * The access line's route= and path= with Dispatch's own routes and paths (/api/, /ws/): no other
 * line holds them, since the daemon's and the listener's are under /v1/, so either alone is a read
 * of the request line by its text attributes.
 */
const ACCESS_ROUTE = new RegExp(`${ATTRIBUTE_START}(?:route|path)=/(?:api|ws)/`, "g");
/**
 * The access line's method= with an HTTP method and status= with a code: the daemon's own lines
 * hold such keys too, so they read the request line only on a line that names it (ACCESS_LINE).
 */
const ACCESS_ATTRIBUTE = new RegExp(
  `${ATTRIBUTE_START}(?:method=(?:GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\\b|status=\\d)`,
  "g"
);
/** The access line's message, in any form. */
const ACCESS_LINE = "dispatch: request";

/**
 * Every line of `files`, keyed by path from the repository root, that reads the server's text form
 * raw: by one of `messages` after msg=, or by the access line's text attributes. It passes over the
 * Go files of packages/envoy's module, which are the analyzer's (packages/envoy/infra is a module of
 * its own, which the analyzer's vet does not reach, so its files are this rule's), this rule's own
 * files, the shared readers, history, fixtures (testdata/, fixtures/, captured .stderr files) and
 * captured lines (a match its line's time= stamp comes before), which are lines rather than reads,
 * and a line that names the Cloud form beside the text form.
 */
export function rawTextReads(
  files: ReadonlyMap<string, string>,
  messages: readonly string[]
): TextRead[] {
  const rawRead = rawReadOf(messages);
  const reads: TextRead[] = [];
  for (const [path, text] of [...files].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))) {
    const fixture =
      path.endsWith(".stderr") ||
      path
        .split("/")
        .slice(0, -1)
        .some((segment) => segment === "testdata" || segment === "fixtures");
    const analyzers =
      path.startsWith("packages/envoy/") &&
      !path.startsWith("packages/envoy/infra/") &&
      path.endsWith(".go");
    if (fixture || analyzers || isHistory(path)) continue;
    if (SHARED_READERS.includes(path) || OWN_FILES.includes(path)) continue;
    // One substring pass skips a file that holds no key a read needs before any pattern runs.
    if (!PREFILTER_KEYS.some((key) => text.includes(key))) continue;
    text.split("\n").forEach((line, index) => {
      if (!PREFILTER_KEYS.some((key) => line.includes(key)) || CLOUD_FORM.test(line)) return;
      const uncaptured = (pattern: RegExp) =>
        [...line.matchAll(pattern)].some(
          (match) => !CAPTURED_STAMP.test(line.slice(0, match.index))
        );
      const accessRoute = [...line.matchAll(ACCESS_ROUTE)].some((match) => {
        const before = line.slice(0, match.index + match[0].indexOf("="));
        return (
          !CAPTURED_STAMP.test(before) &&
          !SHELL_ASSIGNMENT.test(before.replace(/(?:route|path)$/, ""))
        );
      });
      if (
        uncaptured(rawRead) ||
        accessRoute ||
        (line.includes(ACCESS_LINE) && uncaptured(ACCESS_ATTRIBUTE))
      ) {
        reads.push({ path, line: index + 1, text: line.trim() });
      }
    });
  }
  return reads;
}

/**
 * The reads `census` admits none of, and each entry of `census` that admits no read: the two
 * things the rule reports.
 */
export function judge(
  reads: readonly TextRead[],
  census: Record<string, Record<string, Entry>>
): { unadmitted: TextRead[]; stale: StaleEntry[] } {
  const admitting = new Set<string>();
  const unadmitted = reads.filter((read) => {
    const texts = Object.keys(census[read.path] ?? {}).filter((text) => read.text.includes(text));
    for (const text of texts) admitting.add(`${read.path}\0${text}`);
    return texts.length === 0;
  });
  const stale = Object.entries(census).flatMap(([path, texts]) =>
    Object.keys(texts)
      .filter((text) => !admitting.has(`${path}\0${text}`))
      .map((text) => ({ path, text }))
  );
  return { unadmitted, stale };
}

/**
 * Every text file under `root`, keyed by its path from `root`. A file that holds a NUL byte is not
 * text. A symlink is followed, as Bazel's runfiles are symlinks to the files.
 */
export function treeFiles(root: string): Map<string, string> {
  const files = new Map<string, string>();
  const walk = (directory: string) => {
    for (const entry of readdirSync(join(root, directory), { withFileTypes: true })) {
      const path = directory === "" ? entry.name : `${directory}/${entry.name}`;
      const status = entry.isSymbolicLink()
        ? statSync(join(root, path), { throwIfNoEntry: false })
        : entry;
      if (status?.isDirectory()) {
        if (!SKIPPED_DIRECTORIES.includes(entry.name)) walk(path);
      } else if (status?.isFile() && reads(path)) {
        const bytes = readFileSync(join(root, path));
        if (!bytes.includes(0)) files.set(path, bytes.toString("utf8"));
      }
    }
  };
  walk("");
  return files;
}
