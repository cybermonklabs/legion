// The rule that refuses a raw read of the Dispatch server's text form outside the shared readers,
// over every file of the repository but the Go files of packages/envoy's module, which the code-rule
// analyzer textreaders holds to the same rule (packages/envoy/internal/lint/textreaders): the
// daemon's Go files, packages/envoy/infra's Go module, the tests in other languages, the scripts,
// the documents, the JSON and YAML files (workflows' run scripts, manifests, the records of a
// query) and each script without an extension that starts with #!.
//
// A raw read is a match on a line of msg= (not as a member of another name, so jsonPayload.msg= is
// none; a pattern's escape or quantifier before it is no name), any run of quotes, backslashes,
// question marks, dots, a group's opening and an alternation's members, and one of the server's
// messages, each a line of the analyzer's messages.txt; or of the access line's text attributes
// (route=, path=, method=, status=, below): slog's text form, which the server writes, read by
// hand. A CloudWatch filter that splits a text line into words (m=%^msg=.envoy$%, w2=nats, ...)
// reads the message its words make. A bare level=WARN is none, since the daemon's own lines hold it
// too. The shared readers take every form the server and its writers write, so a reader that goes
// through them reads whatever form a build writes; a read of the text form beside a read of the
// Cloud form is a read all the same, and a census entry. Each case of the analyzer's
// testdata/cases.txt is judged by both halves of the rule, so the two cannot part.
//
// This half reads each line's literal text, so a read whose text a program assembles (a shell's
// variable, an f-string, a template's placeholder) passes, and so may a pattern's spelling that the
// shared cases do not hold: the census of later reads that the switch of the server's log form
// takes is the backstop for both.
//
// Three kinds of line read no build's output, and the rule passes over them as it does fixtures: a
// captured line inside a test file, a string that starts with a whole time= stamp (a date and a time
// to the second, or a placeholder of a template literal, which the test fills) and holds none of a
// regular expression's own syntax, which the test feeds a reader as its input; a shell statement's
// assignment of an access key outside a quoted string, which names no line; and history
// (docs/plans, docs/solutions, docs/superpowers, the changelogs and their fragments), which says
// what was true when it was written and which no role rewrites.
//
// The rule fails on a raw read that no entry of TEXT_READERS admits, a read beyond its entry's count
// among them, and on nothing else. Its default mode is this test's run, from the repository root:
//
//   bazel test //scripts:bun_test_text_readers
//
// (bun test scripts/text-readers.test.ts outside Bazel). An entry that admits fewer reads than its
// count, or none (a stale entry: no read of its file holds its text, or its file is gone), fails
// nothing, so a change that deletes a read, or the file that holds it, fails no check because the
// read's entry is left. The stale mode reports each stale entry, and the test fails on one; whoever
// merges main runs it as two commands, this test's from the repository root:
//
//   bazel test //scripts:bun_test_text_readers --test_env=TEXT_READERS_STALE=1
//
// (TEXT_READERS_STALE=1 bun test scripts/text-readers.test.ts outside Bazel), and the analyzer's flag
// stale over the Go files of packages/envoy in a build Job, whose command its package comment gives
// with that of its default mode.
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
 * reads no build's output: the directories AGENTS.md names, by their path from the root, and the
 * changelogs and their fragments' directories, by their name anywhere.
 */
export const HISTORY_DIRECTORIES = ["docs/plans/", "docs/solutions/", "docs/superpowers/"];
export const HISTORY_NAMES = ["CHANGELOG.md", ".changes"];

function isHistory(path: string): boolean {
  return (
    HISTORY_DIRECTORIES.some((directory) => path.startsWith(directory)) ||
    path.split("/").some((name) => HISTORY_NAMES.includes(name))
  );
}

/**
 * Whether the rule passes over the file at `path` by its path alone: history, the shared readers and
 * this rule's own files, so that the tree's walk reads none of them.
 */
function passedOver(path: string): boolean {
  return isHistory(path) || SHARED_READERS.includes(path) || OWN_FILES.includes(path);
}

/**
 * Whether the file at `path` is a test, whose captured lines are the lines it feeds a reader: by its
 * name (a .test. or .spec. file, a Go _test.go file, a Python test_ or _test file, a shell _test.sh
 * file) or a __tests__ directory.
 */
export function isTestFile(path: string): boolean {
  const name = path.slice(path.lastIndexOf("/") + 1);
  return (
    /\.(?:test|spec)\.[^.]+$/.test(name) ||
    /_test\.(?:go|py|sh)$/.test(name) ||
    /^test_.*\.py$/.test(name) ||
    path.split("/").includes("__tests__")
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
 * nothing reads, and their count, the number of raw reads of the file that hold the text, which the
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

const MAIN_WORKFLOW_PRODUCTION_READS: Entry = {
  class: CLASSES.changesWithTheFormat,
  evidence:
    "main added it after 5b70d2ad1add: the file is not in 5b70d2ad1add's tree, and git log -S of the text names faa1c4d6d5, taking work into a running workflow (#11988), which git merge-base --is-ancestor finds on origin/main",
  reads: 1,
};

const ROLE_HOLDER_FIXTURE: Entry = {
  class: CLASSES.ownLogger,
  evidence:
    "fragments of a row of the role-holder proof's reader over its captured fixtures, testdata/scratch-dispatch-lines/text.stderr and json.stderr, which the test changes into a line the reader refuses, and whose JSON row follows it: the parser's text fixture",
  reads: 1,
};

/**
 * The census of the raw reads the rule admits: each file, by its path from the repository root, and
 * the text of the reads it admits there, with their class, evidence and count. A read is admitted
 * where its text stands on the read's line over the read's key, up to the entry's count of the
 * places it stands so in the file (judge). An entry that admits fewer reads than its count fails no
 * check, and the stale mode reports it (this file's header): whoever converts a read takes its entry
 * out, or whoever merges main next.
 */
export const TEXT_READERS: Record<string, Record<string, Entry>> = {
  "packages/daemon/internal/daemon/outbox_scratch_dispatch_test.go": {
    'msg="dispatch: listening" addr=127.0.0.1:%d': OUTBOX_SCRATCH_DISPATCH,
    'msg="dispatch: request"': OUTBOX_SCRATCH_DISPATCH,
  },
  "packages/daemon/internal/daemon/role_holders_real_sessions_live_test.go": {
    'msg="dispatch: request"': ROLE_HOLDER_FIXTURE,
    'msg="dispatch: requested"': ROLE_HOLDER_FIXTURE,
    "status=200": ROLE_HOLDER_FIXTURE,
    "status=notastatus": ROLE_HOLDER_FIXTURE,
  },
  "packages/dispatch/e2e/acceptance/ci-reconcile-reads.sh": {
    'msg="ci reconcile pass"': MAIN_CI_RECONCILE_READS,
    'msg="ci reconcile reads a head again later': MAIN_CI_RECONCILE_READS,
    'msg=\\"ci reconcile repaired a head\'s CI record\\"': MAIN_CI_RECONCILE_READS,
    'msg="ci reconcile stamped a head from its read"': { ...MAIN_CI_RECONCILE_READS, reads: 3 },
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
  "scripts/e2e/workflow-production-judge.ts": {
    "method=PATCH route=/api/v1/issues/{key} path=/api/v1/issues/": MAIN_WORKFLOW_PRODUCTION_READS,
  },
  "scripts/e2e/workflow-production.sh": {
    "method=PATCH route=/api/v1/issues/{key} path=/api/v1/issues/": MAIN_WORKFLOW_PRODUCTION_READS,
  },
};

/** A whole stamp's time: a date and a time to the second, with an optional fraction and its zone. */
const FULL_TIME = String.raw`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`;
/**
 * The start of a captured line: at the start of a line, after the quote that opens a string or
 * after a string's escaped newline, a whole time= stamp, or a placeholder in its place, then white
 * space. A placeholder stands for a stamp only in a template literal, which the test fills.
 */
const CAPTURED_STAMP = new RegExp(
  String.raw`(^\s*|['"\x60]|\\n)(time=(?:${FULL_TIME}|(\$\{[^}]*\})))(?=\s|$)`,
  "g"
);
/**
 * A regular expression's own syntax, which no line of a log holds: a class escape or an escaped dot,
 * a dot, class or group under a quantifier, a negated class, a group's flags, an alternation within
 * a group, or an anchor that ends the line.
 */
const PATTERN_SYNTAX = /\\[sSdDwWbB.]|[.\])][*+?]|\[\^|\(\?|\([^()]*\|[^()]*\)|\$$/;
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

/**
 * Whether the walk reads the file at `path`: one of READ_KINDS or the Go of READ_GO_ROOTS, and none
 * the rule passes over by its path alone.
 */
function reads(path: string): boolean {
  return (
    !passedOver(path) &&
    (READ_KINDS.some((kind) => path.endsWith(kind)) ||
      (path.endsWith(".go") && READ_GO_ROOTS.some((root) => path.startsWith(root))))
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

/**
 * One raw read of the server's text form: its file, its line, the line's text, and where on it the
 * read's key (msg=, route=, path=, method= or status=) starts.
 */
export interface TextRead {
  path: string;
  line: number;
  at: number;
  text: string;
}

/** An entry of a census that admits fewer reads than its count: the reads of its file that hold its text. */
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

/**
 * A pattern's escape: of a letter, of a code in hex, octal or Unicode, or of any other mark (\b, \s,
 * \x20, \x{20}, \040, \u0020, \.).
 */
const ESCAPE = String.raw`\\(?:x\{[\dA-Fa-f]+\}|x[\dA-Fa-f]{2}|u[\dA-Fa-f]{4}|[0-7]{1,3}|[A-Za-z]|[^A-Za-z\d])`;
/**
 * What may stand just before a key of the text form, whatever character it ends in: the line's
 * start; an escape; a quantifier (+, *, {n}, {n,} or {n,m}, lazy or not) of an escape or of a
 * character that is no word character (.+, ]*, \s+, a space's +); or a ? of an escape, a dot, a
 * class or a group. Elsewhere such a character makes the key a member of another name, as a word's
 * + and a URL's ? do. The analyzer's keyStarts takes the same.
 */
const KEY_AFTER = String.raw`^|${ESCAPE}|(?:${ESCAPE}|\W)(?:[+*]|\{\d+(?:,\d*)?\})\??|(?:${ESCAPE}|[.\])])\?`;
/**
 * What may stand between msg= and the message: any run of quotes, backslashes, question marks, dots,
 * a group's opening (( or (?:) and an alternation's members (text with no |, ) or " up to a |), as
 * in msg=\\?"dispatch: and msg="(?:outbox|dispatch: listening)", as the analyzer's messageAfterKey
 * takes. A member starts with no character another part starts with, so the pattern never tries two
 * ways over the same text.
 */
const MESSAGE_BEFORE = String.raw`(?:[\\"?.]|\((?:\?:)?|(?:[^|)"\\?.(][^|)"]*)?\|)*`;

/**
 * The pattern of a raw read of one of `messages`: msg= after KEY_AFTER or after any character but .
 * and a word character, MESSAGE_BEFORE, and the message.
 */
function rawReadOf(messages: readonly string[]): RegExp {
  const quoted = messages.map((message) => message.replaceAll(/[.*+?^${}()|[\]\\]/g, "\\$&"));
  return new RegExp(`(?<=${KEY_AFTER}|[^.\\w])msg=${MESSAGE_BEFORE}(?:${quoted.join("|")})`, "g");
}

/**
 * The start of an attribute of the access line: after KEY_AFTER, or after any character but -, ., a
 * word character, {, a comma, [, +, ? or &, where the same key is a flag (--method=), a JSON member
 * (jsonPayload.route=), a metric's label ({method=) or a query parameter (?status=, &status=,
 * q=a+status=), none of them the text line's. A lookbehind consumes nothing, so a key right after
 * another key's value starts a match too.
 */
const ATTRIBUTE_START = String.raw`(?<=${KEY_AFTER}|[^-.\w{,\[+?&])`;
/**
 * The start of a route= or path= value that only the server's access line holds: one under a root
 * of the server's own routes (/api/, /ws/, /auth/, /debug/), one of its probes and its metrics
 * (/healthz, /readyz, /livez, /metrics), or / alone, never a prefix of another path, since the
 * daemon's and the listener's lines hold paths under /v1/; each slash may be escaped. The
 * analyzer's accessRoot is the same.
 */
const ACCESS_ROOT = String.raw`\\*/(?:(?:api|ws|auth|debug)\\*/|(?:healthz|readyz|livez|metrics)(?![-\w])|(?=\\*['"\x60]|\s|\$(?![{(\w])|$))`;
/**
 * The access line's route= and path= with a value that ACCESS_ROOT starts, and route= with the
 * router's own route values, unmatched and refused: either alone is a read of the request line by
 * its text attributes.
 */
const ACCESS_ROUTE = new RegExp(
  `${ATTRIBUTE_START}(?:(?:route|path)=${ACCESS_ROOT}|route=(?:unmatched|refused)(?![-\\w]))`,
  "g"
);
/**
 * The access line's four keys beside its message, whatever value follows but a shell's expansion
 * ($?, $code) or a format's verb (%d), an empty value too: the daemon's own lines hold such keys
 * but never the message, so they read the request line only on a line that names it
 * (ACCESS_LINE).
 */
const ACCESS_ATTRIBUTE = new RegExp(`${ATTRIBUTE_START}(?:route|path|method|status)=(?![$%])`, "g");
/** A shell's declaring keyword with its flags, and the space before the name it declares. */
const SHELL_KEYWORD = String.raw`(?:readonly|local|export|declare)(?:\s+-\w+)*\s+`;
/**
 * What comes before a key that a shell statement assigns: a declaring keyword at the line's start
 * (readonly route=/api/...), or ;, && or || and spaces and a keyword or none (&& status=done,
 * ; status=("${PIPESTATUS[@]}")). A single | is left out: an assignment after one runs in a
 * pipeline's subshell and sets nothing a reader uses, while a pattern's alternation holds one
 * (( elapsed_ms=[0-9]{4,}| status=5)). The analyzer's shellStatement is the same.
 */
const SHELL_STATEMENT = new RegExp(
  String.raw`(?:^\s*${SHELL_KEYWORD}|(?:;|&&|\|\|)\s*(?:${SHELL_KEYWORD})?)$`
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
 * Whether the key at `at` of `line` is a shell statement's assignment, which names no line: after
 * SHELL_STATEMENT, or alone at the line's start in a shell's file (`shell`), where a bare
 * path=/api/... assigns; and outside every quoted string, as a shell reads its quotes: outside
 * one, a backslash escapes the next character; inside '...', nothing escapes and only ' closes;
 * inside "...", a backslash escapes and only " closes. The analyzer's assignedInShell is the same
 * but for the bare key, since it reads no shell's file.
 */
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

/**
 * The spans of `line`, a line of a test file, as [start, end), that are captured lines: each from a
 * captured stamp (a placeholder only after a template literal's backquote) to the end of the string
 * its quote opens (the next like quote with as many backslashes before it), or to the end of the
 * line, that holds no pattern's syntax after its stamp.
 */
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

/**
 * Every raw read of the server's text form in `files`, keyed by path from the repository root, in
 * their files' and lines' order: each match on a line of one of `messages` after msg=, or of the
 * access line's text attributes, by where its key starts, so that a line with two reads holds two.
 * It passes over the Go files of packages/envoy's module, which are the analyzer's
 * (packages/envoy/infra is a module of its own, which the analyzer's vet does not reach, so its
 * files are this rule's), this rule's own files, the shared readers, history, fixtures (testdata/,
 * fixtures/, *.fixture/, captured .stderr files), a test file's captured lines, which are lines
 * rather than reads, and a shell statement's assignment of an access key (assignedInShell).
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
    if (fixture || analyzers || passedOver(path)) continue;
    // One substring pass skips a file that holds no key a read needs before any pattern runs.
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

/**
 * A CloudWatch filter that splits a text line into words: the word whose pattern reads msg= and the
 * message's first word, and the words after it (w2=, w3= and on), from its msg= key.
 */
const CLOUDWATCH_WORDS = /(?<==%\^)msg=([^$%]*)\$%((?:,\s*w\d+=[^,\]\s]+)*)/g;

/**
 * The read of `filter`, a match of CLOUDWATCH_WORDS, a CloudWatch filter that splits a text line
 * into words, as msg= and its words joined by spaces: the first word's leading dot, the pattern's
 * stand-in for the quote, stripped, and a final *, which makes the last word a prefix, dropped. So
 * a filter that reads one of the server's messages by its words is read as the message it splits.
 */
function cloudWatchRead(filter: RegExpExecArray): string {
  const [, first = "", rest = ""] = filter;
  const words = rest
    .split(",")
    .map((word) => word.trim().replace(/^w\d+=/, ""))
    .filter((word) => word !== "");
  return `msg=${[first.replace(/^\./, ""), ...words].join(" ").replace(/\*$/, "")}`;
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
 * the two things the rule reports. An entry admits a read where its text stands on the read's line
 * over the read's key, and counts each place its text stands there once, so one text that holds
 * two keys of one read (route= and path=) is one read, and a second read of the text on the line is
 * another. `reads` are in their files' order.
 */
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

/**
 * Every text file under `root` that the rule reads, keyed by its path from `root`, but those of a
 * fixture directory and those it passes over by their paths, which it reads none of. A file that
 * holds a NUL byte is not text, and a file without an extension is read only where it starts with
 * #!. A symlink is followed, as Bazel's runfiles are symlinks to the files.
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
