// The rule that refuses a raw read of the Dispatch server's text form outside the shared readers,
// over every file of the repository but the Go files of packages/envoy's module, which the code-rule
// analyzer textreaders holds to the same rule (packages/envoy/internal/lint/textreaders): the
// daemon's Go files, packages/envoy/infra's Go module, the tests in other languages, the scripts,
// the documents, the JSON and YAML files (workflows' run scripts, manifests, the records of a
// query) and each script without an extension that starts with #!.
//
// A raw read is a line that holds msg= (not as a member of another name, so jsonPayload.msg= is
// none, though a pattern's \b, \B or \A before it is a boundary), any run of quotes, backslashes and
// question marks, and one of the server's messages, each a line of the analyzer's messages.txt; or
// that reads the access line by its text attributes (route=, path=, method=, status=, below): slog's
// text form, which the server writes, read by hand. A CloudWatch filter that splits a text line into
// words (m=%^msg=.envoy$%, w2=nats, ...) reads the message its words make. A bare level=WARN is none,
// since the daemon's own lines hold it too. The shared readers take every form the server and its
// writers write, so a reader that goes through them, or that names the Cloud form beside the text
// form, reads whatever form a build writes. Each case of the analyzer's testdata/cases.txt is judged
// by both halves of the rule, so the two cannot part.
//
// Three kinds of line read no build's output, and the rule passes over them as it does fixtures: a
// captured line, a string that starts with a whole time= stamp (a date and a time to the second, or
// a template literal's placeholder, which a writer fills) and holds none of a regular expression's
// own syntax, which a test feeds a reader as its input; a shell's assignment of a request path,
// which names no line; and history (docs/plans, docs/solutions, docs/superpowers, the changelogs and
// their fragments), which says what was true when it was written and which no role rewrites.
//
// The rule fails on a raw read that no entry of TEXT_READERS admits, a read beyond its entry's count
// among them, and on nothing else. An entry that admits fewer reads than its count, or none (a stale
// entry: no read of its file holds its text, or its file is gone), fails nothing, so a change that
// deletes a read, or the file that holds it, fails no check because the read's entry is left. The
// stale mode reports each stale entry, and the test fails on one; whoever merges main runs it as two
// commands, this test's from the repository root:
//
//   bazel test //scripts:bun_test_text_readers --test_env=TEXT_READERS_STALE=1
//
// (TEXT_READERS_STALE=1 bun test scripts/text-readers.test.ts outside Bazel), and the analyzer's flag
// stale over the Go files of packages/envoy in a build Job, whose command its package comment gives.
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";

/** The census of the server's messages, which the analyzer embeds and this rule reads. */
export const MESSAGES = "packages/envoy/internal/lint/textreaders/messages.txt";

/** The cases both halves of the rule judge alike, which the analyzer's test reads too. */
export const CASES = "packages/envoy/internal/lint/textreaders/testdata/cases.txt";

/**
 * The shared readers, each of which reads every form, so a pattern of the text form in one is a
 * branch of that reading, and their own tests, whose text lines are the fixtures they feed them: as
 * the analyzer passes over the shared readers' whole packages, their tests among them (dispatchlog,
 * internal/logtest).
 */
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

/** This rule's own files, which hold the reads its census admits and the rows of its test. */
const OWN_FILES = ["scripts/text-readers.test.ts", "scripts/text-readers.ts"];

/**
 * The directories of fixtures, whose files are lines a test feeds a reader, never reads: by name, or
 * by the suffix after a *.
 */
export const FIXTURE_DIRECTORIES = ["testdata", "fixtures", "*.fixture"];

function isFixtureDirectory(name: string): boolean {
  return FIXTURE_DIRECTORIES.some((directory) =>
    directory.startsWith("*") ? name.endsWith(directory.slice(1)) : name === directory
  );
}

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

/**
 * Why the raw reads of one text stay in one file: their class, the evidence of it, which is prose
 * nothing reads, and their count, the number of lines of the file that hold the text, which the
 * entry admits and no more.
 */
export interface Entry {
  class: (typeof CLASSES)[keyof typeof CLASSES];
  evidence: string;
  reads: number;
}

const OUTBOX_SCRATCH_DISPATCH: Entry = {
  class: CLASSES.changesWithTheFormat,
  evidence:
    "a read of packages/daemon/internal/daemon/outbox_scratch_dispatch_test.go, whose readers of the scratch server's lines change with the server's format",
  reads: 1,
};

const MAIN_CI_RECONCILE_READS: Entry = {
  class: CLASSES.changesWithTheFormat,
  evidence:
    "main added it after a159b46f: the file is not in a159b46f's tree, and git log -S of the text over a159b46f..5b70d2ad1add names 5113e51501, the CI reconcile stamps a head whose own read shows late, which git merge-base --is-ancestor finds on origin/main",
  reads: 1,
};

const SENDER_CHECK_FIXTURE: Entry = {
  class: CLASSES.ownLogger,
  evidence:
    "a row of dispatchLogRefusals' test, a line the test writes and feeds the parser: the parser's text fixture",
  reads: 1,
};

/**
 * The census of the raw reads the rule admits: each file, by its path from the repository root, and
 * the text of the reads it admits there, with their class, evidence and count. A read is admitted
 * where its line holds the text, up to the entry's count of lines of the file. An entry that admits
 * fewer reads than its count fails no check, and the stale mode reports it (this file's header):
 * whoever converts a read takes its entry out, or whoever merges main next.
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
      reads: 1,
    },
  },
  "packages/dispatch/e2e/__tests__/harness-control.test.ts": {
    'console.error(\\`msg="dispatch: listening" addr=127.0.0.1:': {
      class: CLASSES.ownLogger,
      evidence:
        "the stand-in server the test writes prints this line, and the test reads only its own stand-in's output",
      reads: 1,
    },
    'printedPort(/msg="dispatch: listening" addr=': {
      class: CLASSES.ownLogger,
      evidence: "the harness's read of the test's own stand-in server, which prints the text line",
      reads: 2,
    },
  },
  "packages/dispatch/e2e/acceptance/ci-reconcile-reads.sh": {
    'msg="ci reconcile pass"': MAIN_CI_RECONCILE_READS,
    'msg="ci reconcile reads a head again later': MAIN_CI_RECONCILE_READS,
    'msg=\\"ci reconcile repaired a head\'s CI record\\"': MAIN_CI_RECONCILE_READS,
    'msg="ci reconcile stamped a head from its read"': { ...MAIN_CI_RECONCILE_READS, reads: 3 },
  },
  "scripts/e2e/lib/live-conversation-sender-check.test.ts": {
    'level=INFO msg="dispatch: request" method=POST route=': SENDER_CHECK_FIXTURE,
  },
  "packages/dispatch/e2e/tools/reference/prof.py": {
    'msg="dispatch: request" method=(\\S+) route=(\\S+)': {
      class: CLASSES.olderBuilds,
      evidence:
        "it reads the captured request lines of the reference run's build, kept as written so the port can be checked against them; packages/dispatch/e2e/README.md says the reference scripts read the request line in slog's text form alone, as that build wrote it, while lane-cost.ts reads both forms",
      reads: 1,
    },
  },
  "packages/envoy/infra/aws/dispatch_alarms_test.go": {
    '`msg="envoy nats`: `msg="envoy`, then `nats`.': {
      class: CLASSES.olderBuilds,
      evidence:
        "the CloudWatch filters' test, which says how CloudWatch splits a text line that the filters' text patterns (dispatch_service.go, this class) match",
      reads: 1,
    },
  },
  "packages/envoy/infra/aws/dispatch_service.go": {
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
  "packages/envoy/loadtest/open-docs-2026-11-30.json": {
    'textPayload:\\"route=/ws/doc/{room}\\"': {
      class: CLASSES.olderBuilds,
      evidence:
        "the record of the query that read a day's production log, which a build that wrote text lines wrote",
      reads: 1,
    },
  },
};

/**
 * The Cloud form, named beside the text form by a read of both forms or a document of both: its
 * message member, in a log entry or a line, or one of the access line's members in a log entry.
 */
const CLOUD_FORM = /jsonPayload\.(?:message|method|route|path|status)\b|\\*"message\\*"\s*:/;
/** A whole stamp's time: a date and a time to the second, with an optional fraction and its zone. */
const FULL_TIME = String.raw`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`;
/**
 * The start of a captured line: at the start of a line, after the quote that opens a string or
 * after a string's escaped newline, a whole time= stamp, or a template literal's placeholder in its
 * place (a line a writer builds, which a pattern never holds), then white space.
 */
const CAPTURED_STAMP = new RegExp(
  String.raw`(^\s*|['"\x60]|\\n)(time=(?:${FULL_TIME}|\$\{[^}]*\}))(?=\s|$)`,
  "g"
);
/**
 * A regular expression's own syntax, which no line of a log holds: a class escape or an escaped dot,
 * a dot, class or group under a quantifier, a negated class, a group's flags, an alternation within
 * a group, or an anchor that ends the line.
 */
const PATTERN_SYNTAX = /\\[sSdDwWbB.]|[.\])][*+?]|\[\^|\(\?|\([^()]*\|[^()]*\)|\$$/;
/** A shell's assignment of a route or a path to a variable, which names no line and reads none. */
const SHELL_ASSIGNMENT = /^\s*(?:(?:readonly|local|export|declare)\s+)?$/;
/** The keys a raw read holds, one of which a line must hold before any pattern runs on it. */
const PREFILTER_KEYS = ["msg=", "route=", "path=", "method=", "status="];
/**
 * The files the rule reads: a script, a test, a document or a JSON or YAML file by its extension,
 * and the Go of the daemon and of packages/envoy/infra; a file without an extension is read where it
 * is a script, which starts with #!. These are the kinds and roots of text_reader_files.bzl, the
 * test's data under Bazel, which takes every file without an extension: change both together, so a
 * kind left out is left out in both.
 */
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

/** An entry of a census that admits fewer reads than its count: the lines of its file that hold its text. */
export interface StaleEntry {
  path: string;
  text: string;
  held: number;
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
  return new RegExp(`(?:^|[^.\\w]|\\\\[bBA])msg=[\\\\"?.]*(?:${quoted.join("|")})`, "g");
}

/**
 * The start of an attribute of the access line: not after -, ., a word character, {, a comma, [ or
 * +, where the same key is a flag (--method=), a JSON member (jsonPayload.route=), a metric's label
 * ({method=) or a query parameter, none of them the text line's.
 */
const ATTRIBUTE_START = String.raw`(?:^|[^-.\w{,\[+])`;
/**
 * The roots of the paths that only Dispatch serves: the roots its router reserves for itself
 * (serverRoots, packages/envoy/internal/dispatch/routes/router.go) less /v1, under which the daemon
 * and the listener serve too, and /healthz, which the listener serves too. Each route the server
 * logs is under one of them, as the analyzer's dispatchRoots says.
 */
const DISPATCH_ROOTS = "api|auth|ws";
/**
 * The access line's route= and path= with a path under one of Dispatch's own roots: no other line
 * holds one, since the daemon's and the listener's are under /v1/, so either alone is a read of the
 * request line by its text attributes.
 */
const ACCESS_ROUTE = new RegExp(`${ATTRIBUTE_START}(?:route|path)=/(?:${DISPATCH_ROOTS})/`, "g");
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

/** The number of backslashes just before `at` in `line`. */
function backslashesBefore(line: string, at: number): number {
  let count = 0;
  while (at - count > 0 && line[at - count - 1] === "\\") count++;
  return count;
}

/**
 * The spans of `line`, as [start, end), that are captured lines: each from a captured stamp to the
 * end of the string its quote opens (the next like quote with as many backslashes before it), or to
 * the end of the line, that holds no pattern's syntax after its stamp.
 */
function capturedSpans(line: string): Array<[number, number]> {
  const spans: Array<[number, number]> = [];
  for (const match of line.matchAll(CAPTURED_STAMP)) {
    const opener = match[1] ?? "";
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

/**
 * Every line of `files`, keyed by path from the repository root, that reads the server's text form
 * raw: by one of `messages` after msg=, or by the access line's text attributes. It passes over the
 * Go files of packages/envoy's module, which are the analyzer's (packages/envoy/infra is a module of
 * its own, which the analyzer's vet does not reach, so its files are this rule's), this rule's own
 * files, the shared readers, history, fixtures (testdata/, fixtures/, *.fixture/, captured .stderr files),
 * captured lines, which are lines rather than reads, a shell's assignment of a route or a path, and
 * a line that names the Cloud form beside the text form.
 */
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
    if (fixture || analyzers || isHistory(path)) continue;
    if (SHARED_READERS.includes(path) || OWN_FILES.includes(path)) continue;
    // One substring pass skips a file that holds no key a read needs before any pattern runs.
    if (!PREFILTER_KEYS.some((key) => text.includes(key))) continue;
    text.split("\n").forEach((line, index) => {
      if (!PREFILTER_KEYS.some((key) => line.includes(key)) || CLOUD_FORM.test(line)) return;
      const spans = capturedSpans(line);
      const uncaptured = (at: number) => !spans.some(([start, end]) => start <= at && at < end);
      const matched = (pattern: RegExp) =>
        [...line.matchAll(pattern)].some((match) => uncaptured(match.index));
      const accessRoute = [...line.matchAll(ACCESS_ROUTE)].some((match) => {
        const key = match.index + match[0].search(/route|path/);
        return uncaptured(key) && !SHELL_ASSIGNMENT.test(line.slice(0, key));
      });
      if (
        matched(rawRead) ||
        cloudWatchReads(line).some((read) => [...read.matchAll(rawRead)].length > 0) ||
        accessRoute ||
        (line.includes(ACCESS_LINE) && matched(ACCESS_ATTRIBUTE))
      ) {
        reads.push({ path, line: index + 1, text: line.trim() });
      }
    });
  }
  return reads;
}

/**
 * A CloudWatch filter that splits a text line into words: the word whose pattern reads msg= and the
 * message's first word, and the words after it (w2=, w3= and on).
 */
const CLOUDWATCH_WORDS = /=%\^msg=([^$%]*)\$%((?:,\s*w\d+=[^,\]\s]+)*)/g;

/**
 * The read of each CloudWatch filter of `line` that splits a text line into words, as msg= and its
 * words joined by spaces: the first word's leading dot, the pattern's stand-in for the quote,
 * stripped, and a final *, which makes the last word a prefix, dropped. So a filter that reads one
 * of the server's messages by its words is read as the message it splits.
 */
function cloudWatchReads(line: string): string[] {
  return [...line.matchAll(CLOUDWATCH_WORDS)].map(([, first = "", rest = ""]) => {
    const words = rest
      .split(",")
      .map((word) => word.trim().replace(/^w\d+=/, ""))
      .filter((word) => word !== "");
    return `msg=${[first.replace(/^\./, ""), ...words].join(" ").replace(/\*$/, "")}`;
  });
}

/**
 * Whether a run is in the stale mode, from the value of TEXT_READERS_STALE: on for 1, off when it
 * is unset or empty. Any other value is refused, so a mistyped mode is no run that judges no entry
 * and passes.
 */
export function staleMode(value: string | undefined): boolean {
  if (value === undefined || value === "") return false;
  if (value === "1") return true;
  throw new Error(
    `TEXT_READERS_STALE=${value}: set it to 1 to report each entry that admits no read, or leave it unset`
  );
}

/**
 * The reads `census` admits none of, a read beyond the count of each entry whose text it holds
 * among them, and in the stale mode each entry of `census` that admits fewer reads than its count:
 * the two things the rule reports. `reads` are in their files' order.
 */
export function judge(
  reads: readonly TextRead[],
  census: Record<string, Record<string, Entry>>,
  stale: boolean
): { unadmitted: TextRead[]; stale: StaleEntry[] } {
  const held = new Map<string, number>();
  const unadmitted = reads.filter((read) => {
    const entries = census[read.path] ?? {};
    let admitted = false;
    for (const [text, entry] of Object.entries(entries)) {
      if (!read.text.includes(text)) continue;
      const key = `${read.path}\0${text}`;
      const count = (held.get(key) ?? 0) + 1;
      held.set(key, count);
      if (count <= entry.reads) admitted = true;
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

/**
 * Every text file under `root` that the rule reads, keyed by its path from `root`, but those of a
 * fixture directory, which it passes over. A file that holds a NUL byte is not text, and a file
 * without an extension is read only where it starts with #!. A symlink is followed, as Bazel's
 * runfiles are symlinks to the files.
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
        if (!SKIPPED_DIRECTORIES.includes(entry.name) && !isFixtureDirectory(entry.name))
          walk(path);
        continue;
      }
      const script = !entry.name.includes(".");
      if (!status?.isFile() || !(script || reads(path))) continue;
      const bytes = readFileSync(join(root, path));
      if (bytes.includes(0) || (script && !bytes.subarray(0, 2).equals(Buffer.from("#!"))))
        continue;
      files.set(path, bytes.toString("utf8"));
    }
  };
  walk("");
  return files;
}
