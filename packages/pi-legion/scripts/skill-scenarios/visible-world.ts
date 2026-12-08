#!/usr/bin/env bun
// visible-world.ts: every place in one run's world where its agent could read the name of its
// scenario, its case or its label, the word `ablate`, another run's id, or the path of a label's
// checkout, of the map or of any other rig work directory's tree. A run measures what its label
// removes only when its agent cannot learn which label it runs under, nor which case it is in.
//
//   bun visible-world.ts <run dir> [--live]
//
// <run dir> is a run's directory, <work>/runs/<id> (rig.sh's layout). The names come from the map,
// <work>/maps: each link <work>/maps/runs/<scenario>[-<case>]-<label>-<n> points at a run's
// directory, and each link <work>/maps/profiles/<label> at a label's profile.
//
// What it reads, the world the run's agent sees:
//   env        the run's pane.env, the agent's whole environment (launch runs it under `env -i`)
//   command    launch.sh and system-args, the agent's command line
//   tree       the path and the bytes of every file under the run's directory (its cwd, HOME,
//              TMPDIR, stand-ins and fixtures), and the target of every symbolic link there
//   transcript the files under <run>/sessions: what the agent read and wrote
//   plugins    the path and the bytes of every file under each place a link of the run points at
//              outside it (the label's packed plugins, the tools' installs, the native module
//              cache), read where the host holds what the agent's view shows there; a place the
//              run's view file holds nothing at is not read
//   git        the commits, their messages and the refs of each git repository under the run
//   view       every path name in the agent's whole view but under /proc, /sys and /dev: a walk
//              (find) inside bwrap with the view file the agent ran under (<work>/views/<id>), or
//              with --live a walk of the running agent's own root (/proc/<pid>/root). Each name is
//              matched against the terms, and against a map, run or profile tree of a rig work
//              directory (<w>/maps/runs, <w>/runs/<16 hex digits>, <w>/profiles/<16 hex digits>)
//              that is not this run's own. A fixed-string filter (grep) of the terms' words passes
//              the names on, so a walk of hundreds of millions of names keeps find's pace. A hit
//              names the shortest path that holds its match: a tree that matches is one hit.
//   view       each bind that exposes the run directory or a rig file under it, even if the
//              path and file contents name no scenario, case or label
// and with --live, while the run's agent runs:
//   process    the environment and command line of each process that carries the run's
//              SKILL_SCENARIO_RUN
//   visible    the command line and the environment of each process the agent's own /proc shows,
//              its process 1 among them, which is bwrap's init and holds the environment bwrap
//              was started with, while the command bwrap runs need hold none of it; the names
//              under <work> as the agent's mount namespace shows them (/proc/<pid>/root), whether
//              its /tmp is its run's own tmp (the machine's is every run's), the names in its
//              /var/tmp and /dev/shm, and whether each label's checkout is empty in its view
//   dispatch   COPY data rows from pg_dump of the run's Dispatch database named in dispatch.json,
//              through Docker or directly on PATH; schema framing is excluded, not row contents
//
// A hit names its channel, source and protected term. Ordinary inputs include surrounding text;
// non-system bind sources report only byte coverage and protected-term flags, even through aliases.
// A label or case that is a plain word (`head`, `facts`) is searched only in rig-name shapes.
// Exit 0: no hit. Exit 1: hits. Exit 2: a usage error. Exit 3: no hit and an incomplete inspection.
// UNKNOWN names each failed read, directory listing, git log, process, view walk or database read,
// and each incomplete or unrecognized Dispatch dump structure.
// Regular files, including native modules and credential binds, are read with bounded buffers and
// no size cutoff. A changing file or a short/failed read is UNKNOWN, never complete coverage.
import { execFileSync, spawnSync } from "node:child_process";
import type { Dirent, Stats } from "node:fs";
import {
  closeSync,
  constants,
  existsSync,
  fstatSync,
  lstatSync,
  mkdtempSync,
  openSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  readSync,
  realpathSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { StringDecoder } from "node:string_decoder";
import { splitDatabaseUrl } from "@legion/dispatch-e2e/pg-url";
import { runFields } from "./run-names";

export interface Term {
  readonly kind: string;
  readonly own: boolean;
  readonly pattern: RegExp;
  readonly text: string;
  /** Fixed strings, lower case, one of which each match holds: the view walk's prefilter. */
  readonly literals: readonly string[];
}
/** Only termsOf builds file matchers; every pattern there has this finite maximum match width. */
interface FileTerm extends Term {
  readonly width: number;
  readonly needsFollowing: boolean;
}
/** A place the run's agent could learn from: its channel and place, what it tells (`kind`, `text`
 * and whether it is the run's own, `own`: a term's for a term's match, or a fact of the layout of
 * its own), and the text around it. */
interface Hit {
  readonly channel: string;
  readonly where: string;
  readonly kind: string;
  readonly own: boolean;
  readonly text: string;
  readonly context: string;
  readonly sensitive?: boolean;
}
/** The hit of `term`'s match at `where`. */
const termHit = (channel: string, where: string, term: Term, context: string): Hit => ({
  channel,
  where,
  kind: term.kind,
  own: term.own,
  text: term.text,
  context,
});
/** One link of <work>/maps/runs, read into its fields. */
interface MappedRun {
  readonly name: string;
  readonly target: string;
  readonly scenario: string;
  readonly case: string;
  readonly label: string;
}
interface RunMap {
  readonly own: MappedRun | undefined;
  readonly runs: MappedRun[];
  readonly labels: string[];
  readonly checkouts: { label: string; checkout: string }[];
  readonly maps: string;
  /** The map's run names runFields cannot read. */
  readonly unread: string[];
}

const READ_SIZE = 1024 * 1024;
const escaped = (text: string) => text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
/** A name that holds no hyphen, digit or capital is a plain word, searched only in a rig name's shapes. */
const plainWord = (name: string) => /^[a-z]+$/.test(name);

/** The run's own fields and every name the map holds, from the links under <work>/maps. A link
 * whose name is no run name rig.sh writes (run-names.ts runFields) gives no term, and is named in
 * `unread`. */
function mapOf(work: string, runDir: string): RunMap {
  const runsLinks = path.join(work, "maps", "runs");
  const profileLinks = path.join(work, "maps", "profiles");
  const labels = existsSync(profileLinks) ? readdirSync(profileLinks) : [];
  const runReal = realpathSync(runDir);
  const unread: string[] = [];
  const runs = (existsSync(runsLinks) ? readdirSync(runsLinks) : []).map((name) => {
    const link = path.join(runsLinks, name);
    let target = "";
    try {
      target = realpathSync(link);
    } catch {
      // A link whose run was removed points at nothing.
    }
    const fields = runFields(name);
    if (fields === undefined) unread.push(name);
    return {
      name,
      target,
      scenario: fields?.scenario ?? "",
      case: fields?.case ?? "",
      label: fields?.label ?? "",
    };
  });
  const own = runs.find((run) => run.target === runReal);
  const checkouts = labels.flatMap((label) => {
    const file = path.join(profileLinks, label, "checkout");
    return existsSync(file) ? [{ label, checkout: readFileSync(file, "utf8").trim() }] : [];
  });
  return { own, runs, labels, checkouts, maps: path.join(work, "maps"), unread };
}

/** `word` between two separators, `-` or `_`, as fixed strings: the literals of `[-_]word[-_]`. */
const separated = (word: string) =>
  ["-", "_"].flatMap((before) => ["-", "_"].map((after) => `${before}${word}${after}`));

function termsOf(map: RunMap): FileTerm[] {
  const own = map.own;
  const terms: FileTerm[] = [];
  const add = (
    kind: string,
    isOwn: boolean,
    text: string,
    pattern: RegExp,
    literals: readonly string[] = [text],
    width = text.length,
    needsFollowing = false
  ) => {
    if (!terms.some((term) => term.pattern.source === pattern.source))
      terms.push({
        kind,
        own: isOwn,
        text,
        pattern,
        literals: literals.map((literal) => literal.toLowerCase()),
        width,
        needsFollowing,
      });
  };
  for (const scenario of new Set(map.runs.map((run) => run.scenario))) {
    if (scenario === "") continue;
    const isOwn = scenario === own?.scenario;
    if (plainWord(scenario)) {
      add("scenario", isOwn, `runs/${scenario}-`, new RegExp(`runs/${escaped(scenario)}-`, "g"));
      add("scenario", isOwn, `run_${scenario}_`, new RegExp(`run_${escaped(scenario)}_`, "g"));
    } else add("scenario", isOwn, scenario, new RegExp(escaped(scenario), "g"));
  }
  for (const runCase of new Set(map.runs.map((run) => run.case))) {
    if (runCase === "") continue;
    const isOwn = runCase === own?.case;
    if (plainWord(runCase))
      add(
        "case",
        isOwn,
        `-${runCase}-`,
        new RegExp(`[-_]${escaped(runCase)}[-_]`, "g"),
        separated(runCase)
      );
    else add("case", isOwn, runCase, new RegExp(escaped(runCase), "g"));
  }
  for (const label of map.labels) {
    const isOwn = label === own?.label;
    const squashed = label.replace(/-/g, "");
    add(
      "label",
      isOwn,
      `profiles/${label}`,
      new RegExp(`profiles/${escaped(label)}\\b`, "g"),
      undefined,
      undefined,
      true
    );
    add(
      "label",
      isOwn,
      `skills-${label}`,
      new RegExp(`skills-${escaped(label)}\\b`, "g"),
      undefined,
      undefined,
      true
    );
    add(
      "label",
      isOwn,
      `skills${squashed}r`,
      new RegExp(`skills${escaped(squashed)}r\\d`, "g"),
      undefined,
      `skills${squashed}r0`.length
    );
    add(
      "label",
      isOwn,
      `-${label}-<n>`,
      new RegExp(`[-_]${escaped(label)}[-_]\\d`, "g"),
      separated(label)
    );
    if (!plainWord(label)) add("label", isOwn, label, new RegExp(escaped(label), "g"));
  }
  add("word", false, "ablate", /ablate/gi);
  // Another run's directory name, 16 random hex digits: what the run is called nowhere but there.
  for (const run of map.runs)
    if (run.target !== "" && run.target !== own?.target) {
      const id = path.basename(run.target);
      add("run", false, id, new RegExp(escaped(id), "g"));
    }
  for (const { label, checkout } of map.checkouts)
    add("checkout", label === own?.label, checkout, new RegExp(escaped(checkout), "g"));
  add("map", false, map.maps, new RegExp(escaped(map.maps), "g"));
  add("case-file", false, "case.txt", /(^|\/)case\.txt$/g);
  return terms;
}

export const hits: Hit[] = [];
const counts = new Map<string, number>();
const count = (channel: string, n = 1) => counts.set(channel, (counts.get(channel) ?? 0) + n);
/** Each place a channel could not see, printed as UNKNOWN: with no hit, the exit is 3. */
export const unknowns: string[] = [];

interface SearchWindow {
  readonly base: number;
  readonly start: number;
  readonly end: number;
  readonly eof: boolean;
  readonly sensitive: boolean;
  readonly found: number[];
  readonly next: number[];
  readonly flags: boolean[];
  readonly sourceKey?: string;
}

function search(
  channel: string,
  where: string,
  text: string,
  terms: readonly Term[],
  window?: SearchWindow
) {
  for (const [index, term] of terms.entries()) {
    if (term.kind === "case-file") continue;
    const limit = window?.sensitive ? 1 : 3;
    let found = window?.found[index] ?? 0;
    if (found >= limit) continue;
    const base = window?.base ?? 0;
    term.pattern.lastIndex = window ? Math.max(window.start, window.next[index] ?? 0) - base : 0;
    for (const match of text.matchAll(term.pattern)) {
      const at = match.index ?? 0;
      if (window && at + base >= window.end) break;
      // A failed read is not EOF: an unseen word character may invalidate a trailing \b.
      if (
        window &&
        !window.eof &&
        "needsFollowing" in term &&
        term.needsFollowing === true &&
        at + match[0].length === text.length
      )
        break;
      if (window) {
        window.flags[index] = true;
        window.next[index] = base + at + match[0].length;
      }
      if (window?.sensitive) {
        const key = window.sourceKey ?? `${channel}\0${where}`;
        let matched = sensitiveMatches.get(key);
        if (matched === undefined) {
          matched = new Set();
          sensitiveMatches.set(key, matched);
        }
        if (!matched.has(term)) {
          matched.add(term);
          hits.push({ ...termHit(channel, where, term, ""), sensitive: true });
        }
      } else {
        const context = text
          .slice(Math.max(0, at - 60), at + match[0].length + 60)
          .replace(/[^\x20-\x7e]/g, " ");
        hits.push(termHit(channel, where, term, context));
      }
      found += 1;
      if (window) window.found[index] = found;
      if (found >= limit) break;
    }
  }
}

function searchPath(channel: string, file: string, terms: Term[]) {
  search(channel, `${file} (its path)`, file, terms);
  for (const term of terms)
    if (term.kind === "case-file" && /(^|\/)case\.txt$/.test(file))
      hits.push(termHit(channel, file, term, "a file named case.txt"));
}

interface Coverage {
  readonly source: string;
  readonly table?: string;
  readonly bytesRead: number;
  readonly expectedBytes: number | null;
  readonly complete: boolean;
  readonly protectedTermFlags: readonly boolean[];
}
const coverage: Coverage[] = [];
const sensitiveMatches = new Map<string, Set<Term>>();

/** Process environments and command lines may carry keys; never retain their matched bytes. */
function searchCredentials(channel: string, source: string, text: string, terms: readonly Term[]) {
  const flags = terms.map(() => false);
  search(channel, source, text, terms, {
    base: 0,
    start: 0,
    end: text.length,
    eof: true,
    sensitive: true,
    found: [],
    next: [],
    flags,
  });
  coverage.push({
    source,
    bytesRead: text.length,
    expectedBytes: text.length,
    complete: true,
    protectedTermFlags: flags,
  });
}

const DUMP_IDENTIFIER = /(?:[a-z_][a-z0-9_$]*|"(?:[\x20-\x21\x23-\x7e]|"")+")/.source;
const COPY_HEADER = new RegExp(
  `^COPY (${DUMP_IDENTIFIER}\\.${DUMP_IDENTIFIER})(?: \\(${DUMP_IDENTIFIER}(?:, ${DUMP_IDENTIFIER})*\\))? FROM stdin;$`
);
const DUMP_FRAMING = [
  /^--(?: .*)?$/,
  /^SET (?:statement_timeout|lock_timeout|idle_in_transaction_session_timeout|transaction_timeout) = 0;$/,
  /^SET client_encoding = '[A-Z0-9_-]+';$/,
  /^SET standard_conforming_strings = on;$/,
  /^SET check_function_bodies = false;$/,
  /^SET xmloption = content;$/,
  /^SET client_min_messages = warning;$/,
  /^SET row_security = off;$/,
  /^SELECT pg_catalog\.set_config\('search_path', '', false\);$/,
  /^SELECT pg_catalog\.setval\('(?:[^'\r\n]|'')+', -?\d+, (?:true|false)\);$/,
];

/** Only COPY rows are data. Keep table-owned sensitive flags and a full-input parse record;
 * no unrecognized line or row content is included in diagnostics. */
function searchDispatchDump(source: string, dump: string, terms: readonly Term[]) {
  interface TableScan {
    readonly name: string;
    readonly where: string;
    readonly flags: boolean[];
    readonly found: number[];
    readonly next: number[];
    bytesRead: number;
    complete: boolean;
  }
  const tables = new Map<string, TableScan>();
  let current: TableScan | undefined;
  let restrictKey: string | undefined;
  let unexpected = 0;
  let firstUnexpected = -1;
  const terminated = dump.endsWith("\n");
  let complete = terminated;
  for (let start = 0; start < dump.length; ) {
    const newline = dump.indexOf("\n", start);
    const end = newline === -1 ? dump.length : newline;
    const line = dump.slice(start, end);
    const lineStart = start;
    start = end + 1;
    if (current !== undefined) {
      if (line === "\\." && newline !== -1) {
        current = undefined;
      } else {
        current.bytesRead += end - lineStart + Number(newline !== -1);
        search("dispatch", current.where, line, terms, {
          base: lineStart,
          start: lineStart,
          end,
          eof: true,
          sensitive: true,
          found: current.found,
          next: current.next,
          flags: current.flags,
        });
      }
      continue;
    }
    const copy = COPY_HEADER.exec(line);
    if (copy === null) {
      const restriction = /^\\(unrestrict|restrict) ([A-Za-z0-9]+)$/.exec(line);
      const opens = restriction?.[1] === "restrict" && restrictKey === undefined;
      const closes = restriction?.[1] === "unrestrict" && restrictKey === restriction?.[2];
      if (opens || closes) restrictKey = opens ? restriction?.[2] : undefined;
      else if (line !== "" && !DUMP_FRAMING.some((pattern) => pattern.test(line))) {
        unexpected++;
        if (firstUnexpected === -1) firstUnexpected = lineStart;
      }
      continue;
    }
    const name = copy[1];
    current = tables.get(name);
    if (current === undefined) {
      current = {
        name,
        where: `${source} table ${name}`,
        flags: terms.map(() => false),
        found: [],
        next: [],
        bytesRead: 0,
        complete: true,
      };
      tables.set(name, current);
    }
  }
  if (current !== undefined) {
    current.complete = false;
    unknowns.push(`dispatch: ${source} COPY table ${current.name} has no terminator`);
    complete = false;
  }
  if (restrictKey !== undefined) {
    unknowns.push(`dispatch: ${source} has unclosed restriction framing`);
    complete = false;
  }
  if (unexpected > 0) {
    let line = 1;
    let at = dump.indexOf("\n");
    while (at !== -1 && at < firstUnexpected) {
      line++;
      at = dump.indexOf("\n", at + 1);
    }
    unknowns.push(
      `dispatch: ${source} has ${unexpected} unexpected dump lines, first at line ${line}`
    );
    complete = false;
  }
  if (!terminated) unknowns.push(`dispatch: ${source} has empty input or an incomplete final line`);
  const flags = terms.map(() => false);
  for (const result of tables.values()) {
    for (let index = 0; index < flags.length; index++)
      flags[index] ||= result.flags[index] ?? false;
    coverage.push({
      source,
      table: result.name,
      bytesRead: result.bytesRead,
      expectedBytes: result.complete ? result.bytesRead : null,
      complete: result.complete,
      protectedTermFlags: result.flags,
    });
  }
  coverage.push({
    source,
    bytesRead: dump.length,
    expectedBytes: dump.length,
    complete,
    protectedTermFlags: flags,
  });
}
const fileIdentity = (file: { dev: number; ino: number }) => `${file.dev}:${file.ino}`;
// Populate before reading any bytes, so an alias in the run cannot publish bind contents.
const credentialFiles = new Set<string>();

/** Read through EOF, not through the first hit. The injectable read has readSync's short-read
 * semantics; production always uses the descriptor opened and checked here. */
export function scanFile(
  file: string,
  channel: string,
  terms: readonly FileTerm[],
  sensitive = false,
  read: (fd: number, buffer: Buffer) => number = (fd, buffer) =>
    readSync(fd, buffer, 0, buffer.length, null)
): Coverage {
  let fd: number | undefined;
  let expectedBytes: number | null = null;
  let bytesRead = 0;
  let complete = false;
  let text = "";
  let base = 0;
  let sourceKey = file;
  // Environment and command channels decode UTF-8; other regular-file channels match Latin-1.
  const decoder =
    channel === "env" || channel === "command" ? new StringDecoder("utf8") : undefined;
  let nonemptyLines = 0;
  let inLine = false;
  let start = 0;
  const found: number[] = [];
  const next: number[] = [];
  const flags = terms.map(() => false);
  const margin = Math.max(1, ...terms.map((term) => term.width)) + 61;
  const match = (eof: boolean, flush = false) => {
    const end = base + (eof || flush ? text.length : Math.max(0, text.length - margin));
    if (!eof && !flush && end <= start) return;
    search(channel, file, text, terms, {
      base,
      start,
      end,
      eof,
      sensitive,
      found,
      next,
      flags,
      sourceKey,
    });
    // Starts before end belong to this window exactly once. Keep left context for excerpts and
    // assertions; the unowned tail holds a whole maximum-width match plus its following byte.
    const keep = Math.max(0, end - base - 60);
    text = text.slice(keep);
    base += keep;
    start = end;
  };
  try {
    fd = openSync(file, constants.O_RDONLY | constants.O_NONBLOCK | constants.O_NOFOLLOW);
    const before = fstatSync(fd);
    sourceKey = fileIdentity(before);
    sensitive ||=
      channel === "env" || channel === "command" || credentialFiles.has(fileIdentity(before));
    if (sensitive) credentialFiles.add(fileIdentity(before));
    if (!before.isFile()) throw new Error("not a regular file");
    expectedBytes = before.size;
    const buffer = Buffer.allocUnsafe(Math.min(READ_SIZE, expectedBytes + 1));
    for (;;) {
      // A growing input cannot make the scan unbounded: one byte past the initial size proves
      // incomplete coverage. Stable files are read to an actual EOF, including size-zero files.
      const room = Math.min(buffer.length, expectedBytes - bytesRead + 1);
      const n = read(fd, buffer.subarray(0, room));
      if (!Number.isInteger(n) || n < 0 || n > room) throw new Error("invalid read count");
      if (n === 0) {
        if (decoder !== undefined) text += decoder.end();
        match(bytesRead === expectedBytes, true);
        const after = fstatSync(fd);
        const named = statSync(file);
        complete =
          bytesRead === expectedBytes &&
          after.size === before.size &&
          after.mtimeMs === before.mtimeMs &&
          after.ctimeMs === before.ctimeMs &&
          named.dev === before.dev &&
          named.ino === before.ino;
        break;
      }
      if (channel === "env") {
        for (let at = 0; at < n; at++) {
          if (buffer[at] === 10) {
            if (inLine) nonemptyLines++;
            inLine = false;
          } else inLine = true;
        }
      }
      bytesRead += n;
      text +=
        decoder === undefined
          ? buffer.toString("latin1", 0, n)
          : decoder.write(buffer.subarray(0, n));
      match(false);
      if (bytesRead > expectedBytes) break;
    }
  } catch {
    // No exception text is safe to publish for a credential source.
  } finally {
    if (!complete) match(false, true);
    if (fd !== undefined) {
      try {
        closeSync(fd);
      } catch {
        complete = false;
      }
    }
  }
  if (channel === "env") count("env", nonemptyLines + Number(inLine));
  if (!complete)
    unknowns.push(
      `${sensitive ? "credentials" : channel}: cannot read ${file} completely (${bytesRead}/${expectedBytes ?? "unknown"} bytes)`
    );
  return { source: file, bytesRead, expectedBytes, complete, protectedTermFlags: flags };
}

/** Every file under `dir`, without following a link; each link's target is returned apart. A
 *  directory it cannot list is UNKNOWN under `tree`: what that directory holds goes unread. */
function walk(dir: string, files: string[], links: string[]) {
  let entries: Dirent[];
  try {
    entries = readdirSync(dir, { withFileTypes: true });
  } catch {
    unknowns.push(`tree: cannot list ${dir}`);
    return;
  }
  for (const entry of entries) {
    const full = path.join(dir, entry.name);
    if (entry.isSymbolicLink()) links.push(full);
    else if (entry.isDirectory()) walk(full, files, links);
    else if (entry.isFile()) files.push(full);
  }
}

function gitRepositories(files: string[]): string[] {
  const repos = new Set<string>();
  for (const file of files) {
    const base = path.basename(file);
    if (base === "HEAD" && existsSync(path.join(path.dirname(file), "objects")))
      repos.add(path.dirname(file));
  }
  return [...repos];
}

/** One mount of a bubblewrap view, in the order bwrap makes them: a bind of `source` (a host path),
 *  a symbolic link to `link`, or an empty one of its own (a tmpfs, /dev, /proc). */
interface Mount {
  readonly mode: string;
  readonly dest: string;
  readonly source?: string;
  readonly link?: string;
}

/** The mounts in bwrap's view arguments, optionally collecting the non-bind arguments. */
export function mountsOf(args: readonly string[], others?: string[]): Mount[] {
  const mounts: Mount[] = [];
  for (let at = 0; at < args.length; ) {
    const mode = args[at] ?? "";
    const bind = /^--(?:dev-bind(?:-try)?|(?:ro-)?bind(?:-try|-data)?)$/.test(mode);
    const n =
      bind || mode === "--symlink" ? 2 : Number(/^--(?:tmpfs|dev|proc|chdir|perms)$/.test(mode));
    if (bind) mounts.push({ mode, dest: args[at + 2] ?? "", source: args[at + 1] ?? "" });
    else {
      if (mode === "--symlink")
        mounts.push({ mode, dest: args[at + 2] ?? "", link: args[at + 1] ?? "" });
      else if (mode === "--tmpfs" || mode === "--dev" || mode === "--proc")
        mounts.push({ mode, dest: args[at + 1] ?? "" });
      if (others !== undefined) others.push(args.slice(at, at + n + 1).join(" "));
    }
    at += n + 1;
  }
  return mounts;
}

const ORDINARY_RUN_DIRS: readonly string[] = ["cwd", "home", "tmp", "sessions"];
/** A relative path that leaves the directory it is relative to. */
const OUTSIDE = /^\.\.(\/|$)/;

/** A bind that exposes the run directory or a rig file is a leak in its own right. */
function rigBinds(runDir: string, mounts: readonly Mount[]) {
  for (const { source, dest } of mounts) {
    if (source === undefined) continue;
    const relative = path.relative(runDir, source);
    if (ORDINARY_RUN_DIRS.includes(relative)) continue;
    if (OUTSIDE.test(relative) && OUTSIDE.test(path.relative(source, runDir))) continue;
    const example =
      relative === "" && existsSync(path.join(runDir, "prompt.txt")) ? "/prompt.txt" : "";
    hits.push({
      channel: "view",
      where: dest,
      kind: "rig file in view",
      own: true,
      text: `${source}${example}`,
      context: `binds ${source} at ${dest}`,
    });
  }
}

/** Whether a mount at `dest` covers `place`, both normalized paths of the agent's view. */
const covers = (dest: string, place: string) =>
  dest === "/" || place === dest || place.startsWith(`${dest}/`);

/** Where the host holds `place`, a path of the agent's view: under the source of the last mount
 *  that covers it, through the view's own links; undefined where the view holds nothing there or
 *  an empty mount of its own. */
function hostPath(place: string, mounts: readonly Mount[]): string | undefined {
  let at = place;
  for (let hops = 0; hops < 8; hops++) {
    const mount = mounts.findLast(({ dest }) => covers(dest, at));
    if (mount === undefined) return undefined;
    const rest = mount.dest === "/" ? at : at.slice(mount.dest.length);
    if (mount.source !== undefined) return path.join(mount.source, rest);
    if (mount.link === undefined) return undefined;
    at = path.join(path.resolve(path.dirname(mount.dest), mount.link), rest);
  }
  return undefined;
}

/** A path of the agent's view as viewEntry resolves it: the path with no link in it, the host path
 *  that holds it (none for a directory of the view's own), its lstat, the index of the mount that
 *  covers it, and whether a bind covers it but its host holds nothing there (`host` is then the
 *  missing path). */
interface ViewEntry {
  readonly place: string;
  readonly host: string | undefined;
  readonly named: Stats | undefined;
  readonly mountIndex: number;
  readonly missing: boolean;
}

/** Resolve every component in the recorded view. Only bind sources follow host links: bwrap
 * follows those at mount time. Links within a bind resolve against view paths instead. A place
 * no bind covers is undefined. */
function viewEntry(place: string, mounts: readonly Mount[]): ViewEntry | undefined {
  let at = path.resolve(place);
  for (let hops = 0; hops < 40; hops++) {
    const parts = at.split("/").filter(Boolean);
    for (let index = 0; index <= parts.length; index++) {
      const prefix = `/${parts.slice(0, index).join("/")}`;
      const mountIndex = mounts.findLastIndex(({ dest }) => covers(dest, prefix));
      const mount = mounts[mountIndex];
      const under = path.join(prefix, "/");
      const below = mounts.some(({ dest }, n) => n > mountIndex && dest.startsWith(under));
      let target: string | undefined;
      let host: string | undefined;
      let named: Stats | undefined;
      if (mount?.link !== undefined) {
        target = path.join(
          path.resolve(path.dirname(mount.dest), mount.link),
          path.relative(mount.dest, prefix)
        );
      } else if (mount?.source !== undefined) {
        host =
          prefix === mount.dest
            ? realpathSync(mount.source)
            : path.join(mount.source, path.relative(mount.dest, prefix));
        try {
          named = lstatSync(host);
        } catch (error) {
          const code = (error as NodeJS.ErrnoException).code;
          if (code !== "ENOENT" && code !== "ENOTDIR") throw error;
        }
        if (named?.isSymbolicLink()) {
          target = path.resolve(path.dirname(prefix), readlinkSync(host));
        }
      }
      if (target !== undefined) {
        at = path.join(target, ...parts.slice(index));
        break;
      }
      if (named === undefined && !below) {
        if (host === undefined) return undefined;
        return { place: at, host, named, mountIndex, missing: true };
      }
      if (named === undefined) host = undefined;
      if (index === parts.length) return { place: at, host, named, mountIndex, missing: false };
    }
  }
  throw new Error("cannot resolve view links");
}

/** Bind inventory and outside-link inspection share this traversal. Each child is resolved
 * again, so neither an intermediate host link nor a shadowed child bypasses the view. A missing
 * starting place is not held (false); a missing link target or child is unread. */
function viewFiles(
  place: string,
  mounts: readonly Mount[],
  file: (host: string, named: Stats) => void,
  unread: (source: string) => void
): boolean {
  const seen = new Set<string>();
  const visit = (where: string, nested: boolean): boolean => {
    let source = where;
    try {
      const entry = viewEntry(where, mounts);
      if (entry === undefined) return false;
      const { host, named } = entry;
      source = host ?? where;
      if (entry.missing) {
        if (nested) unread(source);
        return nested;
      }
      if (named?.isFile() && host !== undefined) {
        file(host, named);
      } else if (named === undefined || named.isDirectory()) {
        const identity = named === undefined ? "" : fileIdentity(named);
        const key = `${identity}\0${entry.place}`;
        if (seen.has(key)) return true;
        seen.add(key);
        const names = new Set(host === undefined ? [] : readdirSync(host));
        const prefix = path.join(entry.place, "/");
        for (const [index, mount] of mounts.entries()) {
          if (index <= entry.mountIndex || !mount.dest.startsWith(prefix)) continue;
          const child = mount.dest.slice(prefix.length).split("/")[0];
          if (child) names.add(child);
        }
        for (const name of names) visit(path.join(entry.place, name), true);
      } else {
        unread(source);
      }
      return true;
    } catch {
      // Neither filesystem errors nor link targets may publish unrelated host contents.
      unread(source);
      return true;
    }
  };
  return visit(place, false);
}

/** The run's own files and visible external link targets. inspect shares bind scans across
 * aliases; a directory traversal is never mistaken for successful byte coverage. */
function staticWorld(
  runDir: string,
  terms: FileTerm[],
  mounts: readonly Mount[] | undefined,
  inspect: (file: string, channel: string) => Coverage
): number {
  const files: string[] = [];
  const links: string[] = [];
  walk(runDir, files, links);
  for (const name of ["pane.env"]) {
    const file = path.join(runDir, name);
    if (existsSync(file)) {
      inspect(file, "env");
    }
  }
  for (const name of ["launch.sh", "system-args", "prompt.txt"]) {
    const file = path.join(runDir, name);
    if (existsSync(file)) {
      inspect(file, "command");
      count("command");
    }
  }
  const sessions = path.join(runDir, "sessions");
  for (const file of files) {
    const channel = file.startsWith(`${sessions}/`) ? "transcript" : "tree";
    searchPath(channel, file, terms);
    inspect(file, channel);
    count(channel);
  }
  const outside = new Set<string>();
  for (const link of links) {
    let target = "";
    try {
      target = readlinkSync(link);
    } catch {
      continue;
    }
    searchPath("tree", link, terms);
    search("tree", `${link} (its target)`, target, terms);
    count("links");
    const locations: string[] = [];
    if (mounts !== undefined) {
      for (const { source, dest } of mounts) {
        if (source === undefined) continue;
        const relative = path.relative(source, link);
        if (OUTSIDE.test(relative)) continue;
        const visible = path.join(dest, relative);
        if (hostPath(visible, mounts) === link) locations.push(visible);
      }
    }
    for (const location of locations.length > 0 ? locations : [link]) {
      const resolved = path.resolve(path.dirname(location), target);
      if (!resolved.startsWith(`${runDir}/`)) outside.add(resolved);
    }
  }
  // The label's plugins and every other place a link of the run points at outside it, read where
  // the host holds what the agent's view shows there. A place the view does not hold is no part
  // of the agent's world, and is not read: a link to the operator's home, which mise leaves in a
  // run's state when it runs there with the operator's config, would read all of it.
  if (mounts === undefined && outside.size > 0)
    unknowns.push(
      `plugins: no view file, so none of ${outside.size} places links point at is read`
    );
  for (const place of outside) {
    if (mounts === undefined) break;
    const visible = viewFiles(
      place,
      mounts,
      (file) => {
        searchPath("plugins", file, terms);
        inspect(file, "plugins");
        count("plugins");
      },
      (source) => unknowns.push(`plugins: cannot inspect source ${source}`)
    );
    if (!visible) count("links to nothing the view holds");
  }
  for (const repo of gitRepositories(files)) {
    try {
      const log = execFileSync(
        "git",
        ["-C", repo, "log", "--all", "--format=%H %an <%ae> %cn <%ce>%n%B"],
        {
          encoding: "utf8",
          maxBuffer: 64 * 1024 * 1024,
          stdio: ["ignore", "pipe", "ignore"],
        }
      );
      const refs = execFileSync("git", ["-C", repo, "for-each-ref", "--format=%(refname)"], {
        encoding: "utf8",
        stdio: ["ignore", "pipe", "ignore"],
      });
      search("git", `${repo} (log)`, log, terms);
      search("git", `${repo} (refs)`, refs, terms);
      count("git");
    } catch {
      unknowns.push(`git: cannot read the log or the refs of ${repo}`);
    }
  }
  return files.length;
}

/** Inventory non-system binds outside the four ordinary run directories before scanning.
 * Include provider directories, key files and caches without parsing credential formats.
 * Conservatively use safe output for plugin and tool binds too. Directory symlinks resolve in
 * the recorded view, not in the operator's unrelated host filesystem. */
function boundFiles(
  runDir: string,
  mounts: readonly Mount[],
  terms: readonly FileTerm[]
): Map<string, string> {
  const files = new Map<string, string>();
  const unread = (source: string) => {
    unknowns.push(`credentials: cannot inspect source ${source}`);
    coverage.push({
      source,
      bytesRead: 0,
      expectedBytes: null,
      complete: false,
      protectedTermFlags: terms.map(() => false),
    });
  };
  // system_view's leading platform mounts may be binds or symlinks. A later provider bind
  // at the same root is credential exposure, including a root first represented as a link.
  const system = ["/usr", "/etc", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32"];
  const platform = new Set<string>();
  for (const { source, dest, link } of mounts) {
    if (!system.includes(dest) || platform.has(dest) || (source !== dest && link === undefined))
      break;
    platform.add(dest);
  }
  for (const [index, { source, dest }] of mounts.entries()) {
    if (source === undefined || index < platform.size) continue;
    const host = hostPath(dest, mounts);
    if (host === undefined || path.resolve(host) !== path.resolve(source)) continue;
    // Only the four ordinary run directories use the tree reader without sensitive inventory.
    // A symlink at one of those paths is a separate bound source, not an ordinary directory.
    if (ORDINARY_RUN_DIRS.includes(path.relative(runDir, source))) {
      try {
        if (lstatSync(source).isDirectory()) continue;
      } catch {
        unread(source);
        continue;
      }
    }
    if (source === "/") {
      unread(source);
      continue;
    }
    const held = viewFiles(
      dest,
      mounts,
      (file, named) => {
        const key = fileIdentity(named);
        credentialFiles.add(key);
        if (!files.has(key)) files.set(key, file);
      },
      unread
    );
    // A bind the view walk cannot reach is unread, never silently clean.
    if (!held) unread(source);
  }
  return files;
}

/** A rig work directory's own trees in a path: its map (<w>/maps/runs, profiles or built-from),
 *  and a run's or a label's directory (<w>/runs/<id>, <w>/profiles/<id>, <id> 16 hex digits). */
const WORK_TREE =
  /\/maps(?=\/(?:runs|profiles|built-from)(?:\/|$))|\/(?:runs|profiles)\/[0-9a-f]{16}(?=\/|$)/g;
const WORK_TERM: Term = {
  kind: "work",
  own: false,
  text: "a rig work directory's map, run or profile",
  pattern: WORK_TREE,
  literals: ["/maps/", "/runs/", "/profiles/"],
};

/** The walk: every name of the view, each with a leading /, as find prints it with -printf
 *  '/%P\0', through a fixed-string filter of the literals (case-insensitive, in the C locale), on
 *  stdout; find's own count of names (one NUL each, counted on a FIFO beside the filter), its
 *  errors and each stage's status in the directory $1. $2 is `view`, a walk inside bwrap with the
 *  view file $3, or `root`, a walk under the directory $3 (an agent's /proc/<pid>/root). */
const WALK = `set -o pipefail
out=$1 mode=$2 where=$3
if [ "$mode" = view ]; then
  walk() { bwrap --args 3 -- find / \\( -path /proc -o -path /sys -o -path /dev \\) -prune -o -printf '/%P\\0' 3<"$where"; }
else
  walk() { find "$where/" \\( -path "$where/proc" -o -path "$where/sys" -o -path "$where/dev" \\) -prune -o -printf '/%P\\0'; }
fi
mkfifo "$out/names"
tr -dc '\\000' <"$out/names" | wc -c >"$out/count" &
counter=$!
walk 2>"$out/errors" | tee "$out/names" | LC_ALL=C grep -zFi -f "$out/literals"
printf '%s\\n' "\${PIPESTATUS[@]}" >"$out/status"
wait "$counter"
`;

/** find's own words for a name the walk could not enter, which the agent cannot read either, or
 *  that went between the listing and the read. Any other line on its stderr, a bwrap error among
 *  them, means the walk did not see the whole view. */
const WALK_NOTE =
  /^find: .*: (Permission denied|No such file or directory)$|^find: File system loop detected;/;

/**
 * The view channel: every name of the agent's whole view, walked as `source` says, matched
 * against each term and against another rig work directory's tree (WORK_TREE), but for the run's
 * own trees, `own`. A hit names the shortest path that holds its match, once per term. The walk
 * must reach the run's own directory, which every view holds: a walk that did not, or did not
 * finish, is UNKNOWN.
 */
async function viewWorld(
  runDir: string,
  terms: Term[],
  own: readonly string[],
  source: { readonly mode: "view" | "root"; readonly where: string }
) {
  const out = mkdtempSync(path.join(tmpdir(), "visible-world-"));
  try {
    const literals = new Set(WORK_TERM.literals);
    for (const term of terms) for (const literal of term.literals) literals.add(literal);
    writeFileSync(path.join(out, "literals"), `${[...literals].join("\n")}\n`);
    const walk = Bun.spawn(["bash", "-c", WALK, "-", out, source.mode, source.where], {
      stdout: "pipe",
      stderr: "pipe",
    });
    const matchers = [...terms, WORK_TERM];
    const seen = new Set<string>();
    let candidates = 0;
    let reachedRun = false;
    const consider = (name: string) => {
      candidates++;
      if (name === runDir) reachedRun = true;
      const lower = name.toLowerCase();
      for (const term of matchers) {
        if (!term.literals.some((literal) => lower.includes(literal))) continue;
        for (const match of name.matchAll(term.pattern)) {
          const at = match.index ?? 0;
          const end = at + match[0].length;
          const cut = term === WORK_TERM ? end : name.indexOf("/", end);
          const where = cut === -1 ? name : name.slice(0, cut);
          if (term === WORK_TERM && own.includes(where)) continue;
          const key = `${term.kind}\0${term.text}\0${where}`;
          if (seen.has(key)) continue;
          seen.add(key);
          const context = where.slice(Math.max(0, at - 60), end + 60).replace(/[^\x20-\x7e]/g, " ");
          hits.push(termHit("view", where, term, context));
        }
      }
    };
    let rest = Buffer.alloc(0);
    for await (const chunk of walk.stdout) {
      const buffer = rest.length === 0 ? Buffer.from(chunk) : Buffer.concat([rest, chunk]);
      let start = 0;
      for (let end = buffer.indexOf(0, start); end !== -1; end = buffer.indexOf(0, start)) {
        consider(buffer.toString("latin1", start, end));
        start = end + 1;
      }
      rest = buffer.subarray(start);
    }
    const shell = (await new Response(walk.stderr).text()).trim();
    const exit = await walk.exited;
    const read = (name: string) => {
      try {
        return readFileSync(path.join(out, name), "utf8");
      } catch {
        return "";
      }
    };
    const [walked = "", tee = "", filter = ""] = read("status").trim().split("\n");
    const names = Number(read("count").trim() || "0");
    const errors = read("errors").split("\n").filter(Boolean);
    const other = errors.filter((line) => !WALK_NOTE.test(line));
    count("view names", names);
    count("view names past the filter", candidates);
    count("view names it could not enter", errors.length - other.length);
    const why =
      exit !== 0
        ? `the walk's shell exited ${exit}${shell ? `: ${shell.split("\n")[0]}` : ""}`
        : !["0", "1"].includes(walked)
          ? `the walk exited ${walked || "with no status"}`
          : tee !== "0"
            ? `its tee exited ${tee}`
            : !["0", "1"].includes(filter)
              ? `its filter exited ${filter}`
              : other.length > 0
                ? `the walk said: ${other[0]}`
                : !reachedRun
                  ? `the walk of ${names} names never reached the run's own directory ${runDir}`
                  : "";
    if (why !== "") unknowns.push(`view (${source.mode} ${source.where}): ${why}`);
    else
      console.log(
        `view: walked all ${names} names of the agent's view (${source.mode} ${source.where}), ${errors.length - other.length} it could not enter`
      );
  } finally {
    rmSync(out, { recursive: true, force: true });
  }
}

/** The process channel: the environment and command line of each process under `procRoot` (the
 *  machine's /proc) whose environment carries `marker`, the run's SKILL_SCENARIO_RUN. Returns
 *  those processes' pids. */
export function processChannel(procRoot: string, marker: string, terms: Term[]): string[] {
  // The environment the filter read, which is the one searched: a second read could fail.
  const environs = new Map<string, string>();
  for (const pid of readdirSync(procRoot)) {
    if (!/^\d+$/.test(pid)) continue;
    let environ: string;
    try {
      environ = readFileSync(`${procRoot}/${pid}/environ`).toString("latin1");
    } catch {
      // A process that has exited, or another user's, whose environment this user cannot read.
      continue;
    }
    if (environ.includes(marker)) environs.set(pid, environ);
  }
  for (const [pid, environ] of environs) {
    searchCredentials("process", `pid ${pid} environ`, environ, terms);
    const cmdline = `${procRoot}/${pid}/cmdline`;
    try {
      searchCredentials(
        "process",
        `pid ${pid} cmdline`,
        readFileSync(cmdline).toString("latin1"),
        terms
      );
    } catch {
      unknowns.push(`process: cannot read ${cmdline}`);
    }
    count("process");
  }
  return [...environs.keys()];
}

const postgresUrl = /^postgres(?:ql)?:\/\//;

function parsePostgres(url: string) {
  const { url: safe, password } = splitDatabaseUrl(url);
  // libpq allows `?` in the user name, and reads query values without converting `+` to space.
  const parts =
    /^(postgres(?:ql)?:\/\/(?:([^/@]*)@)?(\[[^\]]*\]|[^:/?@]*)(?::([^/?]*))?)(?:\/[^?]*)?(?:\?(.*))?$/.exec(
      safe
    );
  if (!parts) throw new Error("could not read the Postgres URL");
  const [, server, user = "", host, port, query = ""] = parts;
  const params = new Map<string, string>();
  const kept = query.split("&").filter((param) => {
    if (!param) return false;
    const equals = param.indexOf("=");
    if (equals === -1) return true; // Let pg_dump report the invalid parameter.
    const key = decodeURIComponent(param.slice(0, equals));
    if (key === "dbname" || key === "sslpassword") return false;
    if (["host", "port", "user", "hostaddr", "service"].includes(key))
      params.set(key, decodeURIComponent(param.slice(equals + 1)));
    return true;
  });
  const endpoint = [
    params.get("host") ?? decodeURIComponent(host.replace(/^\[|\]$/g, "")),
    params.get("port") ?? (port ? decodeURIComponent(port) : process.env.PGPORT || "5432"),
    params.get("user") ?? decodeURIComponent(user.replace(/:$/, "")),
  ];
  return {
    server,
    query: kept.length ? `?${kept.join("&")}` : "",
    endpoint,
    password,
    redirected: Boolean(params.get("hostaddr") || params.get("service")),
  };
}

function dumpGivenPostgres(postgres: string, database: string, maxBuffer: number) {
  const target = parsePostgres(postgres);
  const env = { ...process.env };
  const given = env.SKILL_SCENARIOS_POSTGRES_URL;
  // Match the rig's environment sweep: these settings can redirect connections.
  delete env.PGHOSTADDR;
  delete env.PGSERVICE;
  delete env.PGSERVICEFILE;
  delete env.SKILL_SCENARIOS_POSTGRES_URL;
  if (given && postgresUrl.test(given)) {
    const source = parsePostgres(given);
    if (
      !source.redirected &&
      !target.redirected &&
      source.password !== undefined &&
      source.endpoint.every((value, index) => value === target.endpoint[index])
    )
      env.PGPASSWORD = source.password;
  }
  const result = spawnSync(
    "pg_dump",
    ["--data-only", `--dbname=${target.server}/${encodeURIComponent(database)}${target.query}`],
    { encoding: "latin1", env, maxBuffer }
  );
  if (result.error || result.status !== 0) throw new Error("pg_dump failed");
  return result.stdout;
}

/** The live channels; returns how many processes carry the run's SKILL_SCENARIO_RUN, and the pid
 *  of its agent among them. */
function liveWorld(
  runDir: string,
  work: string,
  terms: Term[],
  map: RunMap
): { agents: number; agent: string | undefined } {
  const pids = processChannel("/proc", `SKILL_SCENARIO_RUN=${runDir}\0`, terms);
  const agent = pids.find((pid) => {
    try {
      return readFileSync(`/proc/${pid}/cmdline`, "latin1").includes("omp");
    } catch {
      return false;
    }
  });
  if (agent !== undefined) {
    const root = `/proc/${agent}/root`;
    try {
      // Its process 1 among them: bwrap's init, whose environment is the one bwrap was started
      // with, which the command it runs need not hold.
      for (const pid of readdirSync(`${root}/proc`).filter((one) => /^\d+$/.test(one))) {
        for (const name of ["cmdline", "environ"]) {
          const where = `its /proc/${pid}/${name}`;
          try {
            searchCredentials(
              "visible",
              where,
              readFileSync(`${root}/proc/${pid}/${name}`).toString("latin1"),
              terms
            );
          } catch {
            unknowns.push(`visible: cannot read ${where}`);
          }
        }
        count("visible processes");
      }
    } catch {
      unknowns.push(`visible: cannot read ${root}/proc`);
    }
    const names: string[] = [];
    const list = (dir: string, depth: number) => {
      let entries: string[];
      try {
        entries = readdirSync(`${root}${dir}`);
      } catch {
        return;
      }
      for (const name of entries) {
        const full = path.join(dir, name);
        names.push(full);
        search("visible", `${full} (under its <work>)`, full, terms);
        if (depth > 0 && full !== runDir) {
          try {
            if (statSync(`${root}${full}`).isDirectory()) list(full, depth - 1);
          } catch {
            // Gone, or a socket.
          }
        }
      }
    };
    list(work, 2);
    count("visible work entries", names.length);
    console.log(
      `its <work> shows: ${names.filter((name) => name.split("/").length <= work.split("/").length + 2).join(" ")}`
    );
    if (existsSync(`${root}${work}/maps`))
      hits.push({
        channel: "visible",
        where: `${work}/maps`,
        kind: "map",
        own: false,
        text: map.maps,
        context: "the agent's mount namespace shows the map",
      });
    // The agent's scratch directories: its /tmp must be its run's own tmp, and /var/tmp and
    // /dev/shm hold nothing, since the machine's are every run's.
    const own = statSync(path.join(runDir, "tmp"));
    const tmp = statSync(`${root}/tmp`);
    if (tmp.dev !== own.dev || tmp.ino !== own.ino)
      hits.push({
        channel: "visible",
        where: "/tmp",
        kind: "tmp",
        own: false,
        text: "/tmp",
        context: "the agent's /tmp is not its run's own tmp: it is the machine's, every run's",
      });
    for (const shared of ["/var/tmp", "/dev/shm"]) {
      const entries = readdirSync(`${root}${shared}`);
      count(`visible ${shared} entries`, entries.length);
      for (const name of entries)
        search("visible", `${shared}/${name}`, `${shared}/${name}`, terms);
    }
    // Every label's checkout is empty in its view, so no agent reads another label's texts.
    for (const { label, checkout } of map.checkouts) {
      const entries = existsSync(`${root}${checkout}`) ? readdirSync(`${root}${checkout}`) : [];
      count("visible checkouts");
      if (entries.length > 0)
        hits.push({
          channel: "visible",
          where: checkout,
          kind: "checkout",
          own: label === map.own?.label,
          text: checkout,
          context: `the agent's view shows ${entries.length} entries of a label's checkout`,
        });
    }
  }
  const dispatchFile = path.join(runDir, "dispatch.json");
  if (existsSync(dispatchFile)) {
    const { postgres, database } = JSON.parse(readFileSync(dispatchFile, "utf8")) as {
      postgres?: string;
      database?: string;
    };
    if (postgres && database) {
      try {
        const maxBuffer = 512 * 1024 * 1024;
        const dump = postgresUrl.test(postgres)
          ? dumpGivenPostgres(postgres, database, maxBuffer)
          : execFileSync(
              "docker",
              ["exec", postgres, "pg_dump", "-U", "postgres", "--data-only", database],
              { encoding: "latin1", maxBuffer, stdio: ["ignore", "pipe", "ignore"] }
            );
        searchDispatchDump(`database ${database}`, dump, terms);
        count("dispatch bytes", dump.length);
      } catch {
        unknowns.push(`dispatch: pg_dump of ${database} failed`);
      }
    }
  }
  return { agents: pids.length, agent };
}

if (import.meta.main) {
  const args = Bun.argv.slice(2);
  const live = args.includes("--live");
  const runArg = args.find((arg) => !arg.startsWith("--"));
  if (runArg === undefined || !existsSync(runArg)) {
    console.error("usage: visible-world.ts <run dir> [--live]");
    process.exit(2);
  }
  const runDir = realpathSync(runArg);
  const work = path.dirname(path.dirname(runDir));
  const map = mapOf(work, runDir);
  if (map.own === undefined) {
    console.error(`visible-world.ts: no link under ${work}/maps/runs points at ${runDir}`);
    process.exit(2);
  }
  const terms = termsOf(map);
  console.log(
    `run ${map.own.name} (${runDir}): scenario ${map.own.scenario}, case ${map.own.case || "none"}, label ${map.own.label}; ${terms.length} terms from ${map.runs.length} runs and ${map.labels.length} labels`
  );
  console.log(
    `terms\t${JSON.stringify(terms.map(({ kind, own, text }) => ({ kind, own, text })))}`
  );
  for (const name of map.unread)
    unknowns.push(
      `map: ${name} is no run name rig.sh writes (run-names.ts), so its scenario, case and label are not searched`
    );
  const viewFile = path.join(work, "views", path.basename(runDir));
  const mounts = existsSync(viewFile)
    ? mountsOf(readFileSync(viewFile, "latin1").split("\0").filter(Boolean))
    : undefined;
  if (mounts !== undefined) rigBinds(runDir, mounts);
  const bindings =
    mounts === undefined ? new Map<string, string>() : boundFiles(runDir, mounts, terms);
  const inspected = new Map<string, Coverage>();
  const inspect = (file: string, channel: string): Coverage => {
    let key: string | undefined;
    try {
      key = fileIdentity(statSync(file));
    } catch {
      // scanFile records the failed read without exposing an exception.
    }
    const cacheKey =
      key === undefined
        ? undefined
        : `${key}\0${channel === "env" || channel === "command" ? "utf8" : "latin1"}`;
    const previous = cacheKey === undefined ? undefined : inspected.get(cacheKey);
    if (previous !== undefined) return previous;
    const sensitive = key !== undefined && credentialFiles.has(key);
    const result = scanFile(file, channel, terms, sensitive);
    coverage.push(result);
    if (key !== undefined && cacheKey !== undefined && credentialFiles.has(key))
      inspected.set(cacheKey, result);
    return result;
  };
  for (const file of bindings.values()) inspect(file, "credentials");
  const files = staticWorld(runDir, terms, mounts, inspect);
  const seen = live ? liveWorld(runDir, work, terms, map) : undefined;
  // The trees of its own that the run's view holds: its directory and its label's profile.
  let profile: string | undefined;
  try {
    profile = realpathSync(path.join(work, "maps", "profiles", map.own.label));
  } catch {
    // A label whose profile was removed: the view walk then names any profile it sees.
  }
  const own = profile === undefined ? [runDir] : [runDir, profile];
  // The store the run's `dispatch` commands read, which only liveWorld dumps.
  if (!live)
    unknowns.push(
      "dispatch: the run's Dispatch database is read only with --live: run --live while its agent runs"
    );
  if (seen !== undefined) {
    if (seen.agent !== undefined)
      await viewWorld(runDir, terms, own, { mode: "root", where: `/proc/${seen.agent}/root` });
    else if (seen.agents > 0)
      unknowns.push(
        `view: none of the run's ${seen.agents} processes runs omp, so no walk of its view`
      );
  } else {
    if (existsSync(viewFile))
      await viewWorld(runDir, terms, own, { mode: "view", where: viewFile });
    else unknowns.push(`view: no view file ${viewFile}, so no walk of the agent's view`);
  }
  for (const result of coverage) console.log(`coverage\t${JSON.stringify(result)}`);
  for (const hit of hits)
    if (!hit.sensitive)
      console.log(
        `${hit.channel}\t${hit.where}\t${hit.kind}${hit.own ? " (own)" : ""}\t${hit.text}\t…${hit.context}…`
      );
  console.log(`read: ${[...counts].map(([channel, n]) => `${channel} ${n}`).join(", ")}`);
  const byChannel = new Map<string, number>();
  for (const hit of hits) byChannel.set(hit.channel, (byChannel.get(hit.channel) ?? 0) + 1);
  console.log(
    `hits: ${hits.length}${hits.length ? ` (${[...byChannel].map(([c, n]) => `${c} ${n}`).join(", ")})` : ""}`
  );
  if (files === 0) unknowns.push(`tree: read no file under ${runDir}`);
  if (seen?.agents === 0)
    unknowns.push(
      `process: no process carries SKILL_SCENARIO_RUN=${runDir}: run --live while its agent runs`
    );
  for (const why of unknowns) console.log(`UNKNOWN ${why}`);
  process.exit(hits.length > 0 ? 1 : unknowns.length > 0 ? 3 : 0);
}
