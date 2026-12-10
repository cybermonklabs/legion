import path from "node:path";

// This scanner reads the shell surfaces the controller scorer needs. It never evaluates a word.
export const UNKNOWN_WORD = "\0";
export const SHELL_ASSIGNMENT = /^[A-Za-z_]\w*\+?=/;

export interface ShellWord {
  value: string;
  raw: string;
  // Where raw starts in the scanned source. A word the scanner did not read, or read from a copy
  // of a text with backslashes taken off (#unescaped), has none.
  start?: number;
  // The original spelling, with ANSI-C escapes and pre-expanded text restored.
  rawForMention?: () => string;
  dynamic?: true;
  // An unquoted `*` or `?`, or a `[` that an unquoted `]` later in the word closes, past escapes,
  // quoted parts and substitutions, or that an expansion after it may close; in a parameter's
  // arm, any unquoted `[` (#word).
  glob?: true;
  // The shell may make the word other than exactly one argument: an unquoted expansion it splits,
  // an unquoted glob or brace, a list (`$@`, `${A[@]}`) or an indirect expansion (`${!x}`, whose x
  // may name a list) in quotes or not, an expansion read in another scan, an open quote or the
  // nesting cutoff.
  split?: true;
  // The word can expand to no word at all, so the shell can run the next word as the command
  // instead (canExpandToNoWord reads the same test). Each part of it is then one of these: an
  // unquoted expansion that can give no text, which no process substitution, arithmetic
  // expansion that bash cannot run as commands (mayRunAsCommands), count (COUNT_PARAMETER), `$#`,
  // `$?` or `$$` is; a double-quoted part, also `$"..."`, that holds one or more list expansions
  // that can give no word (VANISHING_LIST, INDIRECT_LIST) and no text, count or default with text
  // (DEFAULT_OPERATOR); or a brace expansion each of whose alternatives can vanish
  // (#vanishingBrace). A brace, also a sequence one (`{a..c}`), that joins an unquoted `$name` or
  // special parameter before it, or an alternative that ends in `$`, makes the word able to
  // vanish, since bash expands braces before parameters. Where the text sets nullglob (NULLGLOB),
  // a word with a glob can vanish too. An unquoted default with a literal arm can still expand to
  // blanks that splitting removes, so it stays a part that can vanish.
  expansionsOnly?: true;
  alternatives?: readonly WordAlternative[];
  expansions?: readonly ShellExpansion[];
}

interface WordAlternative {
  word: ShellWord;
  // Position of the expansion marker when this is an explicit parameter arm.
  at?: number;
}

interface Substitution {
  script: ShellScript;
  process?: "input" | "output";
  // Where the spelling starts and ends in the scanned source: `$(`, `<(`, `>(` or a backtick
  // through its close.
  start: number;
  end: number;
}

interface SpellingSpan {
  start: number;
  end: number;
  text: string | (() => string);
}

// A command word or here-text holds one unknown character per expansion, and one entry at that
// character's `at`, with one exception: a `$((` whose body bash may run as a command substitution
// (mayRunAsCommands) has two entries at one `at`, the command reading first and the arithmetic
// reading last. Readers that key the entries by `at` keep the last, the arithmetic one: its
// spelling is the same, and its alternatives hold the nested expansions.
export interface ShellExpansion {
  at: number;
  spelling: SpellingSpan["text"];
  substitution?: Substitution;
  alternatives?: readonly WordAlternative[];
  projected?: true;
}

export interface HereInput {
  text: string;
  quoted: boolean;
  expand: boolean;
  expansions?: readonly ShellExpansion[];
  spellings?: Map<number, ShellExpansion>;
}

interface HereDoc extends HereInput {
  delimiter: string;
  stripTabs: boolean;
}

function projectExpansion({ spelling, alternatives }: ShellExpansion, at: number): ShellExpansion {
  // The outer expansion's commands have already been read. Carry only its spelling.
  return { at, spelling, alternatives, projected: true };
}

export interface ShellCommand {
  words: ShellWord[];
  // Record redirection facts once: `>3` names a file, `>&3` a descriptor.
  targets: {
    word: ShellWord;
    // The redirection operator without its leading descriptor digits.
    operator: string;
    writes: boolean;
    descriptor: boolean;
    // The descriptor it opens: the number before its operator, else 0 for `<` and 1 for `>`.
    fd: number;
    stdout: boolean;
    stderr: boolean;
  }[];
  inputs: HereInput[];
  stdin: HereInput | undefined;
  group?: ShellScript;
  // Parenthesized groups have their own shell; brace and compound groups share the caller's.
  subshell?: true;
}

interface Pipeline {
  commands: ShellCommand[];
  // Relative to this script; the caller decides which scripts can pair with pod rows.
  unconditional: boolean;
}

export interface ShellScript {
  pipelines: Pipeline[];
  expansions: ShellScript[];
  opaque: string[];
  // The text it was read from sets nullglob (NULLGLOB): a text that the same shell reads later,
  // an eval's or a here-document's, is read with that option too.
  nullglob?: true;
}

/** A command of a fragment past the nesting bound (flatCommands): its words, the targets of its
 * here-strings, which a shell that reads its stdin reads as commands, and whether a `|` or `|&`
 * sends its output to the next command. */
export interface FlatCommand {
  words: ShellWord[];
  inputs: ShellWord[];
  piped: boolean;
}

interface CompoundFrame {
  close: string;
  casePhase?: "selector" | "in" | "arm" | "pattern" | "body";
  outerCommand: ShellCommand;
  outerStages: ShellCommand[];
  outerGuarded: boolean;
  outerPrefix: boolean;
}

export const MAX_NESTING = 48;
// A redirection operator, after the digits of a descriptor or a `{name}`, with which bash opens a
// new descriptor and names it.
const REDIRECT = /(?:&>>?|(?:[0-9]*|\{[A-Za-z_]\w*\})(?:<<<|<<-?|>>|<>|>&|<&|>\||[<>]))/y;
const OPERATOR = /(?:&&|\|\||\|&|;;&|;;|;&|[;&|()\n])/y;
const WORD_END = /[ \t\r\n;&|()<>]/;
const EXPANSION_CHAR = /[\w#?*!@$-]/;
// A parameter, also an array element whose subscript holds no expansion (an arm with one is read
// from the name on, so the expansion is read), and its operator, after `${`.
const PARAMETER_ARM = /(?:[a-zA-Z_]\w*(?:\[[^\]$`]*\])?|[0-9]+|[@*#?$!_-])(:?[-=+?]|\/[/#%]?)/y;
// A parameter whose expansion may be a word per element, in quotes too: `@`, `A[@]`, and each one
// that starts with `!`, as an indirect `!x` whose x may name a list (`x='A[@]'`) and `!prefix@`
// do. The scanner reads no value, so it takes every `!` form, `${!}` too, and a transformation
// such as `x@Q` for one.
const LIST_PARAMETER = /!|#?(?:@|[A-Za-z_]\w*(?:\[@\]|@))/y;
// The parameters, after `${`, whose expansion in double quotes can give no word at all, read for
// bash 5.2.37: `@` and `name[@]`, with any operator but a `-`, `=` or `?` one (with or without
// `:`), which gives a word or stops the command. A `#` count, an operator on a scalar (`x@Q`)
// and `name[*]` give a word.
const VANISHING_LIST = /(?:@|[A-Za-z_]\w*\[@\])(?!:?[-=?])/y;
// The `!` forms that can be lists, with the same operators after them: the keys `!name[@]`, the
// names `!prefix@`, and an indirect `!name`, `!1`, `!@` or `!*`, whose value may be `@` or `a[@]`
// (with `x=@` and no positional parameters, bash runs the word after `"${!x}"` as the command).
// `${!}`, `${!#}`, `!prefix*` and `!name[*]` give a word.
const INDIRECT_LIST = /!(?:\d+(?!\d)|[@*]|[A-Za-z_]\w*(?:\[@\]|@?(?![\w@*]|\[[@*]\])))(?!:?[-=?])/y;
// A count after `${`: `#` and a parameter, or `#` alone for `$#`, then the close. It expands to a
// number, never to no text, whatever the parameter holds.
const COUNT_PARAMETER = /#(?:[@*#?$!-]|\d+|[A-Za-z_]\w*(?:\[[^\]]*\])?)?\}/y;
// A parameter, also an array element (`a[0]`, `a[@]`) whose subscript holds no expansion, and a
// `:-`, `:=` or `:?` operator after `${`. In double quotes, a `:-` or `:=` expansion is the
// parameter's text or, where that is empty, the operator's word, unsplit, so a word with text
// makes one that always gives text; a `:?` expansion stops the command where the parameter is
// unset or empty, so it always gives text, whatever its word holds. A `?` without `:` can give
// the empty value of a set parameter.
const DEFAULT_OPERATOR = /(?:[a-zA-Z_]\w*(?:\[[^\]$`]*\])?|[0-9]+|[@*#?$!_-]):[-=?]/y;
// A single unquoted character keeps the repeated alternatives unambiguous.
const PLAIN_WORD = /^(?:[^\s'"`$\\*?[\]{}~]|'[^']*'|"[^"$`\\]*")+$/;
const COMPOUNDS: Readonly<Record<string, string>> = {
  if: "fi",
  for: "done",
  select: "done",
  while: "done",
  until: "done",
};
const COMPOUND_SEPARATOR = /^(?:then|elif|else|do|!)$/;
const ANSI_ESCAPE =
  /\\(?:([0-7]{1,3})|x([\da-fA-F]{1,2})|u([\da-fA-F]{1,4})|U([\da-fA-F]{1,8})|c([\s\S])|([\s\S]))/g;
const ANSI_CHARACTERS: Readonly<Record<string, string>> = {
  a: "\x07",
  b: "\b",
  e: "\x1b",
  E: "\x1b",
  f: "\f",
  n: "\n",
  r: "\r",
  t: "\t",
  v: "\v",
};

// $'...' uses ANSI-C rules, including \cX control letters and up to three octal digits.
// echo -e and printf %b stop at \c; echo requires \0 before up to three octal digits, while
// %b also accepts \nnn. printf's format keeps \c literal and takes at most three octal digits.
// Only ANSI-C strings and printf's format remove the backslash from \', \" and \?.
function ansiText(source: string): string {
  return source.replace(ANSI_ESCAPE, (match, octal, hex, shortUnicode, unicode, control, char) => {
    if (control !== undefined) return String.fromCharCode(control.toUpperCase().charCodeAt(0) & 31);
    const codePoint = escapedCodePoint(octal, hex, shortUnicode ?? unicode);
    if (codePoint !== undefined) return codePoint;
    return Object.hasOwn(ANSI_CHARACTERS, char)
      ? ANSI_CHARACTERS[char]
      : /['"?\\]/.test(char)
        ? char
        : match;
  });
}

function escapedCodePoint(
  octal: string | undefined,
  hex: string | undefined,
  unicode: string | undefined
): string | undefined {
  if (octal !== undefined) return String.fromCharCode(parseInt(octal || "0", 8) & 255);
  if (hex !== undefined) return String.fromCharCode(parseInt(hex, 16));
  if (unicode === undefined) return undefined;
  const code = parseInt(unicode, 16);
  return code <= 0x10ffff ? String.fromCodePoint(code) : UNKNOWN_WORD;
}

const PRINTED_ESCAPES = {
  echo: /\\(?:0([0-7]{0,3})|x([\da-fA-F]{1,2})|u([\da-fA-F]{1,4})|U([\da-fA-F]{1,8})|([\s\S]))/g,
  printf: /\\(?:([0-7]{1,3})|x([\da-fA-F]{1,2})|u([\da-fA-F]{1,4})|U([\da-fA-F]{1,8})|([\s\S]))/g,
  "printf-b":
    /\\(?:0?([0-7]{1,3})|x([\da-fA-F]{1,2})|u([\da-fA-F]{1,4})|U([\da-fA-F]{1,8})|([\s\S]))/g,
};

/** Bash's output escapes, separate from the ANSI-C word quoting above. */
export function printedText(
  source: string,
  rule: keyof typeof PRINTED_ESCAPES
): { text: string; stopped: boolean } {
  let text = "";
  let end = 0;
  for (const match of source.matchAll(PRINTED_ESCAPES[rule])) {
    const [raw, octal, hex, shortUnicode, unicode, char = ""] = match;
    text += source.slice(end, match.index);
    if (char === "c" && rule !== "printf") return { text, stopped: true };
    text +=
      escapedCodePoint(octal, hex, shortUnicode ?? unicode) ??
      ANSI_CHARACTERS[char] ??
      (char === "\\" || (rule === "printf" && /['"?]/.test(char)) ? char : raw);
    end = match.index + raw.length;
  }
  return { text: text + source.slice(end), stopped: false };
}

export function quotedText(raw: string): boolean {
  // Quote segments may be adjacent or joined by a literal escaped apostrophe.
  return /^(?:'[^']*'|"[^"$`\\]*")(?:(?:\\')?(?:'[^']*'|"[^"$`\\]*"))*$/.test(raw);
}

export function literalWord(word: ShellWord | undefined): string | undefined {
  return word?.dynamic ? undefined : word?.value;
}

export function plainWord(word: ShellWord | undefined): string | undefined {
  return word !== undefined && PLAIN_WORD.test(word.raw) ? literalWord(word) : undefined;
}

/** The existing descriptor a literal redirection reads: the source of a duplicate or a move
 * (`>&3`, `<&3-`), or the descriptor a path alias names. */
export function redirectedDescriptor({
  descriptor,
  word,
}: ShellCommand["targets"][number]): number | undefined {
  const value = literalWord(word);
  if (descriptor) {
    const source = /^(\d+)-?$/.exec(value ?? "");
    return source === null ? undefined : Number(source[1]);
  }
  const alias = /^\/dev\/(?:fd\/(\d+)|std(in|out|err))$/.exec(path.posix.normalize(value ?? ""));
  if (alias === null) return undefined;
  if (alias[1] !== undefined) return Number(alias[1]);
  return alias[2] === "in" ? 0 : alias[2] === "out" ? 1 : 2;
}

/** Whether a redirection reopens descriptor 0 or 1 as itself, whatever its operator: a duplicate,
 * a move onto itself or a path alias of that descriptor. A read-only reopen of stdout
 * (`1</dev/stdout`) is conservatively taken to keep the pipe; where bash fails the write, no-pod
 * can report a false failure. */
export function reopensDescriptor(target: ShellCommand["targets"][number], fd: 0 | 1): boolean {
  return target.fd === fd && redirectedDescriptor(target) === fd;
}

/** Whether a here-input stays readable on stdin: only through a duplicate or move of stdin, or a
 * path alias opened for reading (`<` or `<>`). A write-only alias (`0>/dev/stdin`) leaves bash
 * nothing to read. */
export function keepsReadableStdin(target: ShellCommand["targets"][number]): boolean {
  return (
    reopensDescriptor(target, 0) &&
    (target.descriptor || target.operator === "<" || target.operator === "<>")
  );
}

function emptyScript(nullglob?: true): ShellScript {
  return { pipelines: [], expansions: [], opaque: [], ...(nullglob && { nullglob }) };
}

// The words bash reads as reserved before a compound command: `!`, and `time` with its option
// `-p` and then `--`. A leading `!` never reaches a command's words; a quoted, later or
// path-named `time` is an ordinary word.
function reservedPrefix(words: readonly ShellWord[]): boolean {
  let last = "";
  for (const { raw } of words) {
    const option =
      (raw === "-p" && last === "time") || (raw === "--" && (last === "time" || last === "-p"));
    if (!option && raw !== "time" && raw !== "!") return false;
    last = raw;
  }
  return true;
}

// A nested substitution, a backtick, a quote, a `#`, the word `case` or a backslash in a `$((`
// body (mayRunAsCommands).
const COMMAND_FORMS = /\$\(|[`'"#\\]|\bcase\b/;

// Whether bash may run a `$(( ... ))` body, the source text from `from` to `to`, as commands (a
// command substitution) rather than as arithmetic. Bash takes the body as arithmetic where a count
// of its parentheses never goes below 0 and ends at 0 (chk_arithsub in bash 5.2's subst.c, read
// for 5.2.37). The text it counts differs from the source only where a nested substitution or an
// ANSI-C quote is printed again, where a backslash comes off (a backslash-newline, an escape in a
// backtick substitution's text) or where an expansion read in another scan (UNKNOWN_WORD) stands
// for text the scan does not hold, and the count steps over quotes and escapes. A body that holds
// none of those forms (COMMAND_FORMS, UNKNOWN_WORD) is the text bash counts, counted as bash
// counts it; a body that holds one is taken to run as commands. So this rule can only wrongly fail
// an inert command, never wrongly pass a start: bash reads `echo $(( 1 # c`, a newline and
// `; kubectl run p ))` as arithmetic, which fails and runs nothing, but the scan also reads the
// body as commands and finds `kubectl run p`.
function mayRunAsCommands(source: string, from: number, to: number): boolean {
  const body = source.slice(from, to);
  if (COMMAND_FORMS.test(body) || body.includes(UNKNOWN_WORD)) return true;
  let count = 0;
  for (const char of body) {
    if (char === "(") count++;
    else if (char === ")" && --count < 0) return true;
  }
  return count !== 0;
}

// The escapes bash takes off a backtick substitution's text before it reads the text (#backtick),
// read for bash 5.2.37: `\\`, `\`` and `\$` (de_backslash in subst.c), and in double quotes `\"`
// too (string_extract_double_quoted). In a double-quoted part of a `${...}` operand that stands
// in double quotes, bash keeps `\"` in a `-` operand and takes it off in a `/` replacement, so
// both copies are read there.
const BACKTICK_ESCAPES = /[\\`$]/;
const QUOTED_BACKTICK_ESCAPES = /[\\`$"]/;
const BACKTICK_COPIES = {
  plain: [BACKTICK_ESCAPES],
  quoted: [QUOTED_BACKTICK_ESCAPES],
  either: [BACKTICK_ESCAPES, QUOTED_BACKTICK_ESCAPES],
} as const;

// A copy of a text with backslashes taken off (#unescaped), and the spellings of the expansions
// read in another scan at their places in it.
interface Copy {
  text: string;
  spellings?: Map<number, ShellExpansion>;
}

// An expansion in a `shopt` command's option words, which may name nullglob: a `$`, a backtick,
// or a brace expansion, a `{` with a `,` or a sequence's `..` after it in the word
// (`null{glob,}`). NULLGLOB reads it, and so does the session's reading of `shopt -s`
// (readSession in scored-runs.ts).
export const OPTION_EXPANSION = /[$`]|\{[^\s;&|()<>]*(?:,|\.\.)/;

// Whether a text may set the shell option nullglob, under which a glob that matches nothing gives
// no word, read by a regex over the whole text with its quotes and backslashes taken out, so that
// `null'glob'` reads as `nullglob`: the name `nullglob` anywhere, also after `bash -O` or in
// `BASHOPTS=`, and a `shopt` whose words hold an expansion (OPTION_EXPANSION), which may name it.
// It takes the option as set too often (after `shopt -u nullglob`, before the `shopt`, in a
// subshell or a comment), and misses a name the text never spells out, as one that an ANSI-C
// escape (`$'null\x67lob'`) or an expansion outside a word `shopt` builds (`$s -s null$g`).
const NULLGLOB = new RegExp(String.raw`nullglob|\bshopt\b[^\n;&|]*(?:${OPTION_EXPANSION.source})`);

// Where the quote or backtick span that opens at `at` closes: at the next `'`, or the next
// unescaped `"` or backtick, also the next unescaped `'` where `escapes` is set, as in `$'...'`;
// or the text's end.
function quoteEnd(source: string, at: number, escapes = source.charAt(at) !== "'"): number {
  const quote = source.charAt(at);
  for (let i = at + 1; i < source.length; i++) {
    const char = source.charAt(i);
    if (char === quote) return i;
    if (char === "\\" && escapes) i++;
  }
  return source.length;
}

// Where the `)` that closes a `(` before `from` stands, past nested parentheses, quotes, backtick
// spans and escapes, and past each `${` to the `}` that closes it, in which no parenthesis counts
// (`$(echo ${x:+)})` closes at its last `)`); or the text's end.
function closingParen(source: string, from: number): number {
  let depth = 0;
  let braces = 0;
  for (let i = from; i < source.length; i++) {
    const char = source.charAt(i);
    if (char === "\\") i++;
    else if (char === "'" || char === '"' || char === "`") i = quoteEnd(source, i);
    else if (char === "$" && source.charAt(i + 1) === "{") {
      braces++;
      i++;
    } else if (char === "}" && braces > 0) braces--;
    else if (braces > 0) continue;
    else if (char === "(") depth++;
    else if (char === ")" && depth-- === 0) return i;
  }
  return source.length;
}

// A substitution's text that closingParen may end at the wrong `)`: one with a `#`, the word
// `case`, a `<<`, a `$'`, a `${`, whose close it may take from a quote or a substitution in it,
// or a quote that holds a `$(` or a backtick (#braceAlternatives).
const MISREAD_SUBSTITUTION = /#|\bcase\b|<<|\$'|\$\{|"[^"]*(?:\$\(|`)|'[^']*(?:\$\(|`)/;

// What the scanners that read one text share. `readings` holds, for each `$((` body decided so
// far, keyed `body:close`, whether bash may run it as commands (#commandReading), and for each
// backtick substitution whose copies were read, keyed by a backtick and `quoting:start:end`,
// true (#backtick). `order` holds the same keys in the order they came, so a failed arithmetic
// read forgets the ones it decided. `copy` marks a text that is a copy with backslashes taken off
// (#unescaped): its offsets are none of the scanned source's, so its words carry no `start`.
// `nullglob` is whether the shell that reads the text has that option set (scanState), under
// which a word with a glob can vanish. `braces` holds, for each `{` that #vanishingBrace decided
// in this text, by its place, what it decided, and `vanishing`, for each text that #vanishingText
// read as a word of its own, whether it can vanish. The scanners and readers of one text share
// them, so each is decided once.
interface ScanState {
  readings: Map<string, boolean>;
  order: string[];
  copy?: true;
  nullglob?: true;
  braces?: Map<number, number | "word" | undefined>;
  vanishing?: Map<string, boolean>;
}

// The state of a scan of `source`. Its shell has nullglob set where the text around it sets the
// option (`nullglob`), or where `source` itself may (NULLGLOB).
function scanState(source: string, nullglob = false): ScanState {
  const sets = nullglob || NULLGLOB.test(source.replace(/['"\\]/g, ""));
  return { readings: new Map(), order: [], ...(sets && { nullglob: true }) };
}

class Scanner {
  #at = 0;
  #spellingSpans?: SpellingSpan[];
  // The arithmetic reads that failed, each by the position where its body started. A start in it
  // is not read as arithmetic again, so a failed read inside another failed read is not read
  // again.
  #notArithmetic = new Set<number>();
  // In a flat reading (flatCommands), the texts it reads, each from its start to its end: the
  // fragment first, then each substitution that #word steps over in a word.
  #flatTexts?: [number, number][];
  constructor(
    private readonly source: string,
    private readonly expandedSpellings?: ReadonlyMap<number, ShellExpansion>,
    private readonly state: ScanState = { readings: new Map(), order: [] }
  ) {}

  #spelling(start: number, end: number, from: number): () => string {
    const spans = this.#spellingSpans;
    const to = spans?.length ?? 0;
    return () => {
      let spelling = "";
      let offset = start;
      for (let i = from; i < to; i++) {
        const span = spans?.[i];
        if (span === undefined) break;
        spelling += this.source.slice(offset, span.start);
        spelling += typeof span.text === "string" ? span.text : span.text();
        offset = span.end;
      }
      return spelling + this.source.slice(offset, end);
    };
  }

  #retainSpelling(at: number) {
    const expansion = this.expandedSpellings?.get(at);
    if (expansion === undefined) return undefined;
    const { spelling } = expansion;
    this.#spellingSpans ??= [];
    this.#spellingSpans.push({ start: at, end: at + 1, text: spelling });
    return expansion;
  }

  #operator(regex: RegExp): string | undefined {
    regex.lastIndex = this.#at;
    return regex.exec(this.source)?.[0];
  }

  #readDocs(docs: HereDoc[]): void {
    const { source } = this;
    for (const doc of docs) {
      while (this.#at < source.length) {
        let line = "";
        let lineSpellings: [number, ShellExpansion][] | undefined;
        for (;;) {
          const end = source.indexOf("\n", this.#at);
          const part = source.slice(this.#at, end === -1 ? source.length : end);
          if (this.expandedSpellings !== undefined) {
            for (
              let i = part.indexOf(UNKNOWN_WORD);
              i !== -1;
              i = part.indexOf(UNKNOWN_WORD, i + 1)
            ) {
              const expansion = this.expandedSpellings.get(this.#at + i);
              if (expansion !== undefined) {
                lineSpellings ??= [];
                lineSpellings.push([line.length + i, expansion]);
              }
            }
          }
          this.#at = end === -1 ? source.length : end + 1;
          // Quote removal on the delimiter disables the backslash-newline join in the body.
          if (doc.expand && end !== -1 && /(?:^|[^\\])(?:\\\\)*\\$/.test(part)) {
            line += part.slice(0, -1);
            continue;
          }
          line += part;
          break;
        }
        const tabs = doc.stripTabs ? (/^\t+/.exec(line)?.[0].length ?? 0) : 0;
        if (tabs > 0) line = line.slice(tabs);
        if (line === doc.delimiter) break;
        if (lineSpellings !== undefined) {
          doc.spellings ??= new Map();
          for (const [at, expansion] of lineSpellings)
            doc.spellings.set(doc.text.length + at - tabs, expansion);
        }
        doc.text += `${line}\n`;
      }
    }
    docs.length = 0;
  }

  #parameter(
    script: ShellScript,
    depth: number,
    globQuoted: boolean,
    at: number
  ): WordAlternative[] {
    PARAMETER_ARM.lastIndex = this.#at;
    const operator = PARAMETER_ARM.exec(this.source)?.[1];
    if (operator !== undefined) this.#at = PARAMETER_ARM.lastIndex;
    const end = operator?.startsWith("/") ? "/" : "}";
    // In double quotes, bash's parser pairs the single quotes in the word of a `-`, `+` or `=`
    // operator, with or without `:`, to find where the operator ends: a `}` or a `"` between two
    // of them ends nothing, and an unpaired one is a parse error, so bash runs nothing and the
    // scan reads the rest of the text into the word. The expansion reads the quotes as text, so a
    // substitution between them runs. A `$'` opens such a pair too, in which a backslash escapes
    // the next character, and the scan reads a substitution in it as well. In a `?` operator, a
    // pattern or a replacement a single quote is a quote (read for 5.2.37).
    const pairedQuotes = globQuoted && operator !== undefined && /[-=+]$/.test(operator);
    // In ${name/pattern/replacement}, the pattern and replacement are different arms.
    const arms = [this.#word(script, depth, end, false, globQuoted, false, pairedQuotes)];
    if (operator?.startsWith("/") && this.source[this.#at] === "/") {
      this.#at++;
      arms.push(this.#word(script, depth, "}", false, globQuoted));
    }
    if (this.source[this.#at] === "}") this.#at++;
    return arms.map((word) => (operator === undefined ? { word } : { word, at }));
  }

  // Read an arithmetic body with the scanner's own word reader so ANSI-C quotes, comments inside
  // `$(...)`, and quotes inside expansions match the rest of the scanner, and a backtick
  // substitution runs to its closing backtick (#backtick), so a `))` or a quote inside it ends
  // nothing. Outside quotes, bash still counts parentheses inside `${...}` before deciding where
  // `(( ... ))` or `$(( ... ))` ends, so unquoted `${...}` stays flat here. On mismatch, roll back
  // and let the caller fall back to the subshell or command-substitution path.
  #arithmetic(script: ShellScript, depth: number): ShellExpansion[] | undefined {
    const { source, state } = this;
    const start = this.#at;
    if (depth >= MAX_NESTING || this.#notArithmetic.has(start)) return undefined;
    const spanStart = this.#spellingSpans?.length ?? 0;
    const opaqueStart = script.opaque.length;
    const readingStart = state.order.length;
    const fail = (): undefined => {
      this.#at = start;
      if (this.#spellingSpans !== undefined) this.#spellingSpans.length = spanStart;
      script.opaque.length = opaqueStart;
      // The body and copy decisions made in this read leave the scan with it.
      for (const key of state.order.splice(readingStart)) state.readings.delete(key);
      this.#notArithmetic.add(start);
      return undefined;
    };
    let parenDepth = 0;
    const expansions: ShellExpansion[] = [];
    while (this.#at < source.length) {
      const char = source.charAt(this.#at);
      if (char === "(") {
        parenDepth++;
        this.#at++;
        continue;
      }
      if (char === ")") {
        if (parenDepth > 0) {
          parenDepth--;
          this.#at++;
          continue;
        }
        if (source.charAt(this.#at + 1) === ")") {
          this.#at += 2;
          return expansions;
        }
        return fail();
      }
      // Arithmetic punctuation is not shell redirection or command syntax.
      if (WORD_END.test(char)) {
        this.#at++;
        continue;
      }
      const before = this.#at;
      const word = this.#word(script, depth, undefined, false, false, true);
      if (word.expansions !== undefined) expansions.push(...word.expansions);
      if (this.#at === before) this.#at++;
    }
    return fail();
  }

  // Whether bash may run a `$((` body as commands (mayRunAsCommands), and the command list it
  // then runs: the text from `body` to the `))` that #arithmetic found and #at is past. A child
  // scanner reads it over the source cut at that `))`, at the same offsets, so expandedSpellings
  // still apply and a here-document operator in the body reads no line after the word. Each body
  // is decided once in the scan of one text (ScanState's readings): the scanner that meets a `$((`
  // first reads its body as commands, and one that meets it again gets the decision with no
  // script. This scanner's walk meets each `$((` in a body before the body's child does, so a
  // child reads as commands only a `$((` that the walk never met, such as one after a `'` in a
  // comment. A copy of a backtick substitution's text (#backtick) is a text of its own, with a
  // ScanState of its own, so it decides its bodies again: a body in such a substitution is read
  // as commands once in the scan of the source and once in the scan of each copy. The time grows
  // polynomially with nested bodies.
  #commandReading(body: number, depth: number): { runs: boolean; script?: ShellScript } {
    const close = this.#at - 2;
    const key = `${body}:${close}`;
    const { readings, order } = this.state;
    const decided = readings.get(key);
    if (decided !== undefined) return { runs: decided };
    const runs = mayRunAsCommands(this.source, body, close);
    readings.set(key, runs);
    order.push(key);
    if (!runs) return { runs };
    const child = new Scanner(this.source.slice(0, close), this.expandedSpellings, this.state);
    child.#at = body;
    return { runs, script: child.read(depth + 1) };
  }

  // A backtick substitution, from #at just past its opening backtick. Bash ends it at the next
  // unescaped backtick, whatever quote stands before that, and reads the text up to there as
  // commands. A child scanner reads that text over the source cut at the closing backtick, at the
  // same offsets, and its spellings join this scanner's. Bash first takes a backslash off some
  // escapes in the text (BACKTICK_COPIES, by `quoting`), so a text that holds one is also read as
  // bash reads it: a scanner of its own reads each copy that takes a backslash off (#unescaped),
  // into the script's expansions, and a substitution nested in escaped backticks is then a
  // backtick substitution of that copy, read the same way. For one span and quoting mode, the
  // copies are read once per scanned text (ScanState's readings), as a `$((` body is
  // (#commandReading), so a span that two readings of a body meet has its copies read once.
  // Past the nesting bound the child keeps the text for the flat reader (opaque), with no copy.
  #backtick(depth: number, quoting: keyof typeof BACKTICK_COPIES = "plain"): ShellScript {
    const { source } = this;
    const { readings, order, nullglob } = this.state;
    const from = this.#at;
    let end = from;
    while (end < source.length && source.charAt(end) !== "`")
      end += source.charAt(end) === "\\" ? 2 : 1;
    end = Math.min(end, source.length);
    const child = new Scanner(source.slice(0, end), this.expandedSpellings, this.state);
    child.#at = from;
    const script = child.read(depth + 1);
    if (child.#spellingSpans !== undefined) {
      this.#spellingSpans ??= [];
      this.#spellingSpans.push(...child.#spellingSpans);
    }
    const key = `\`${quoting}:${from}:${end}`;
    if (depth < MAX_NESTING && !readings.has(key)) {
      readings.set(key, true);
      order.push(key);
      const texts = new Set<string>();
      for (const escapes of BACKTICK_COPIES[quoting]) {
        const copy = this.#unescaped(from, end, escapes);
        if (copy === undefined || texts.has(copy.text)) continue;
        texts.add(copy.text);
        const state: ScanState = { readings: new Map(), order: [], copy: true, nullglob };
        script.expansions.push(new Scanner(copy.text, copy.spellings, state).read(depth + 1));
      }
    }
    this.#at = Math.min(end + 1, source.length);
    return script;
  }

  // The text from `from` to `to` with the backslash taken off each `\` before a character of
  // `escapes` (#backtick), or none where no backslash comes off. An expansion read in another scan
  // stands at an UNKNOWN_WORD character, which keeps any backslash before it, and keeps its
  // spelling at its place in the copy.
  #unescaped(from: number, to: number, escapes: RegExp): Copy | undefined {
    const { source } = this;
    const slash = source.indexOf("\\", from);
    if (slash === -1 || slash >= to) return undefined;
    let text = "";
    let taken = false;
    let spellings: Map<number, ShellExpansion> | undefined;
    for (let i = from; i < to; i++) {
      let char = source.charAt(i);
      if (char === "\\" && escapes.test(source.charAt(i + 1))) {
        char = source.charAt(++i);
        taken = true;
      }
      const expansion = char === UNKNOWN_WORD ? this.expandedSpellings?.get(i) : undefined;
      if (expansion !== undefined) {
        spellings ??= new Map();
        spellings.set(text.length, expansion);
      }
      text += char;
    }
    return taken ? { text, spellings } : undefined;
  }

  // The top-level commas and the `}` of the brace expansion whose `{` is at `at`: past quotes,
  // escapes and backtick spans, and past a `$(`, `<(` or `>(` to its close as this scanner's
  // reader reads it (#substitutionEnd), with a `${` and each nested `{` opening a level, and a
  // `}` at the top level closing only after a comma or a sequence's `..`, within the word. A flat
  // reading, or one past the nesting bound, steps over a substitution to the `)` that balances
  // its parentheses (closingParen) instead, and gives "word", so that the word is taken to be
  // able to vanish, where the substitution's text is one it may misread (MISREAD_SUBSTITUTION).
  // A sequence (`{1..3}`) has no commas. None where that `{` opens no brace expansion: no
  // top-level comma or `..` (a `{a}`), or no `}` that closes it.
  #braceAlternatives(
    at: number,
    depth: number
  ): { commas: number[]; close: number } | "word" | undefined {
    const { source } = this;
    const flat = this.#flatTexts !== undefined || depth + 1 > MAX_NESTING;
    const commas: number[] = [];
    let level = 0;
    let sequence = false;
    for (let i = at + 1; i < source.length; i++) {
      const char = source.charAt(i);
      const next = source.charAt(i + 1);
      if (char === "\\") i++;
      else if (char === "$" && next === "{") {
        level++;
        i++;
      } else if (char === "'" || char === '"' || char === "`") i = quoteEnd(source, i);
      else if (char === "$" && next === "'") i = quoteEnd(source, i + 1, true);
      else if ((char === "$" || char === "<" || char === ">") && next === "(") {
        if (!flat) i = this.#substitutionEnd(i + 2, depth) - 1;
        else {
          const end = closingParen(source, i + 2);
          if (MISREAD_SUBSTITUTION.test(source.slice(i + 2, end))) return "word";
          i = end;
        }
      } else if (WORD_END.test(char)) return undefined;
      else if (char === "}" && level === 0 && (commas.length > 0 || sequence))
        return { commas, close: i };
      else if (char === "{") level++;
      else if (char === "}" && level > 0) level--;
      else if (char === "," && level === 0) commas.push(i);
      else if (char === "." && next === "." && level === 0 && source.charAt(i + 2) !== "}")
        sequence = true;
    }
    return undefined;
  }

  // Where the substitution whose text starts at `from` ends, past its `)`, as this scanner's
  // reader reads it (read), in a state of its own, so that its readings join none of this scan's,
  // and with this scan's brace and word decisions (ScanState's braces and vanishing).
  #substitutionEnd(from: number, depth: number): number {
    this.state.vanishing ??= new Map();
    const { nullglob, braces, vanishing } = this.state;
    const state: ScanState = { readings: new Map(), order: [], nullglob, braces, vanishing };
    const reader = new Scanner(this.source, this.expandedSpellings, state);
    reader.#at = from;
    reader.read(depth + 1, ")");
    return reader.#at;
  }

  // How the brace expansion whose `{` is at `at` can vanish (#braceAlternatives), decided once per
  // text (ScanState's braces): its close, where it has alternatives and each of them is empty or
  // can vanish as a word of its own, read one level deeper (#vanishingText; past the nesting
  // bound an alternative is taken to vanish); "word", so that the word is taken to be able to
  // vanish, where the brace, also a sequence one, joins an expansion around it, since bash
  // expands braces before parameters: an alternative, or a sequence's text, ends in `$`, or
  // `joined` says an unquoted `$name` or special parameter ends right before it (`$x{a,b}` gives
  // `$xa` and `$xb`, and `$x{a..c}` gives `$xa`, `$xb` and `$xc`); and none otherwise.
  #vanishingBrace(at: number, depth: number, joined: boolean): number | "word" | undefined {
    const braces = this.state.braces ?? new Map<number, number | "word" | undefined>();
    this.state.braces = braces;
    if (braces.has(at)) return braces.get(at);
    const brace = this.#braceAlternatives(at, depth);
    let decided: number | "word" | undefined = brace === "word" ? brace : undefined;
    if (typeof brace === "object") {
      const bounds = [at, ...brace.commas, brace.close];
      const texts = bounds.slice(1).map((to, i) => this.source.slice((bounds[i] ?? at) + 1, to));
      const vanishes = (text: string) =>
        text === "" || depth + 1 >= MAX_NESTING || this.#vanishingText(text, depth + 1);
      if (joined || texts.some((text) => text.endsWith("$"))) decided = "word";
      else if (brace.commas.length > 0 && texts.every(vanishes)) decided = brace.close;
    }
    braces.set(at, decided);
    return decided;
  }

  // Whether `text`, read alone as a command word in this scan's shell, can expand to no word,
  // decided once per scan (ScanState's vanishing). A flat reading steps over its substitutions,
  // as it does over its own (flatCommands), and reads none of them.
  #vanishingText(text: string, depth: number): boolean {
    const vanishing = this.state.vanishing ?? new Map<string, boolean>();
    this.state.vanishing = vanishing;
    const decided = vanishing.get(text);
    if (decided !== undefined) return decided;
    const { nullglob } = this.state;
    const state: ScanState = { readings: new Map(), order: [], nullglob, vanishing };
    const scanner = new Scanner(text, undefined, state);
    if (this.#flatTexts !== undefined) scanner.#flatTexts = [];
    const word = scanner.commandWord(depth);
    const vanishes = word.expansionsOnly === true && word.raw === text;
    vanishing.set(text, vanishes);
    return vanishes;
  }

  #word(
    script: ShellScript | undefined,
    depth: number,
    end?: "}" | "/" | "`",
    delimiter = false,
    globQuoted = false,
    arithmetic = false,
    pairedQuotes = false
  ): ShellWord & { delimiterQuoted?: boolean } {
    const { source } = this;
    const start = this.#at;
    const spanStart = this.#spellingSpans?.length ?? 0;
    let value = "";
    let quote: "'" | '"' | undefined;
    let quoted = false;
    let dynamic = false;
    let glob = false;
    // Where in `value` the first unquoted `[` of the word stands, which a later unquoted `]` of
    // the word closes as a glob's bracket (ShellWord's glob).
    let bracket: number | undefined;
    let split = false;
    // Whether the word can expand to no word (ShellWord's expansionsOnly): each part read so far
    // is an unquoted expansion that can give no text, a brace expansion whose alternatives each
    // can vanish, or a double-quoted part that holds one or more list expansions that can give no
    // word and no text, count or default with text. In the double-quoted part being read,
    // `partLists` counts those list expansions, and `partOther` is whether it holds any of the
    // others. `paired` is whether the reading is in a pair of single quotes of an operand
    // (pairedQuotes), `pairEscapes` whether a backslash escapes in that pair, and `braceEnd` where
    // the last brace expansion that can vanish closes. `joined` is whether the word can vanish
    // for a brace that joins an expansion (#vanishingBrace), and `parameterEnd` where the last
    // unquoted `$name` or special parameter ends.
    let vanishes = true;
    let partLists = 0;
    let partOther = false;
    let paired = false;
    let pairEscapes = false;
    let braceEnd = -1;
    let joined = false;
    let parameterEnd = -1;
    let alternatives: WordAlternative[] | undefined;
    let expansions: ShellExpansion[] | undefined;
    const parameterArm = end === "}" || end === "/";
    const readExpansions = script !== undefined && !delimiter;
    // Nothing quotes this place: no quote, and no double quote around the parameter arm. An
    // expansion here is field split, and a glob or a brace here expands.
    const fieldSplit = () => quote === undefined && !globQuoted;
    // One part of the word for `vanishes`: literal text, a list expansion that can give no word,
    // another expansion, or one that always gives text: a process substitution, an arithmetic
    // expansion that bash cannot run as commands (mayRunAsCommands), a count (COUNT_PARAMETER),
    // `$#`, `$?`, `$$` or, in double quotes, a default with text (DEFAULT_OPERATOR). In a
    // double-quoted part, another expansion beside a list keeps no word: `"$x$@"` gives none
    // where both are empty.
    const part = (kind: "text" | "list" | "expansion" | "filled") => {
      if (quote === '"') {
        if (kind === "list") partLists++;
        else if (kind !== "expansion") partOther = true;
      } else if (kind === "text" || kind === "filled") vanishes = false;
    };
    const substitute = (close: ")" | "`", start: number, process?: Substitution["process"]) => {
      const from = this.#spellingSpans?.length ?? 0;
      const flat = this.#flatTexts;
      let substitution: Substitution | undefined;
      if (flat !== undefined) {
        // A flat reading (flatCommands) steps over the substitution to its close and leaves its
        // text, which it reads as commands after its own text.
        const end = close === "`" ? quoteEnd(source, start) : closingParen(source, this.#at);
        flat.push([this.#at, end]);
        this.#at = Math.min(end + 1, source.length);
      } else {
        // The escapes bash takes off a backtick substitution's text here (BACKTICK_COPIES).
        const quoting = quote !== '"' ? "plain" : globQuoted ? "either" : "quoted";
        // The object reads #at for its end after the read has moved it past the close.
        substitution = {
          script: close === ")" ? this.read(depth + 1, close) : this.#backtick(depth, quoting),
          ...(process !== undefined && { process }),
          start,
          end: this.#at,
        };
      }
      part(process === undefined ? "expansion" : "filled");
      expansions ??= [];
      expansions.push({
        at: value.length,
        spelling: this.#spelling(start, this.#at, from),
        ...(substitution !== undefined && { substitution }),
      });
      dynamic = true;
      split ||= process === undefined && fieldSplit();
      value += UNKNOWN_WORD;
    };
    while (this.#at < source.length) {
      const char = source.charAt(this.#at);
      const next = source.charAt(this.#at + 1);
      const process =
        readExpansions &&
        !arithmetic &&
        quote === undefined &&
        (char === "<" || char === ">") &&
        next === "(";
      if (
        quote === undefined &&
        !paired &&
        !process &&
        (char === end || (parameterArm ? char === "}" : WORD_END.test(char)))
      )
        break;
      this.#at++;
      if (
        char === UNKNOWN_WORD ||
        (char === "\\" && quote === undefined && !paired && next === UNKNOWN_WORD)
      ) {
        const at = char === UNKNOWN_WORD ? this.#at - 1 : this.#at;
        const expansion = this.#retainSpelling(at);
        const arms = expansion?.alternatives;
        if (expansion !== undefined && !delimiter) {
          expansions ??= [];
          expansions.push(projectExpansion(expansion, value.length));
          dynamic = true;
          split = true;
        }
        if (!delimiter && arms !== undefined) {
          alternatives ??= [];
          for (const arm of arms) {
            alternatives.push({
              word: arm.word,
              ...(arm.at !== undefined && { at: value.length }),
            });
          }
        }
      }
      if (char === quote) {
        if (quote === '"' && (partLists === 0 || partOther)) vanishes = false;
        quote = undefined;
      } else if (quote === "'") {
        value += char;
      } else if (paired && (char === "'" || char === '"' || char === "\\")) {
        // In a pair of single quotes of a double-quoted operand (pairedQuotes), a quote or a
        // backslash is text, and the next single quote ends the pair; in a pair that a `$`
        // opened, a backslash also takes the next character as text.
        value += char;
        if (char === "\\" && pairEscapes && this.#at < source.length)
          value += source.charAt(this.#at++);
        paired = char !== "'";
        part("text");
      } else if (char === "\\") {
        if (quote === undefined || /["$`\\\n]/.test(next)) {
          // A line continuation removes no quoted character from a heredoc delimiter.
          if (next !== "\n") {
            quoted = true;
            value += next || UNKNOWN_WORD;
            part(next === UNKNOWN_WORD ? "list" : "text");
          }
          if (next !== "") this.#at++;
        } else {
          value += char;
          part("text");
        }
      } else if (
        quote === undefined &&
        pairedQuotes &&
        !paired &&
        (char === "'" || (char === "$" && next === "'"))
      ) {
        // A single quote, or a `$'`, which bash's parser pairs with a backslash escaping in it,
        // opens a pair (pairedQuotes).
        value += char;
        if (char === "$") value += source.charAt(this.#at++);
        paired = true;
        pairEscapes = char === "$";
        part("text");
      } else if (quote === undefined && (char === '"' || char === "'")) {
        quote = char;
        quoted = true;
        partLists = 0;
        partOther = false;
        if (char === "'") vanishes = false;
      } else if (char === "$" && next === "'" && quote === undefined && !pairedQuotes) {
        quoted = true;
        vanishes = false;
        const open = this.#at - 1;
        const body = ++this.#at;
        while (this.#at < source.length && source[this.#at] !== "'") {
          this.#at += source[this.#at] === "\\" && this.#at + 1 < source.length ? 2 : 1;
        }
        const raw = source.slice(body, this.#at);
        let decoded = "";
        let offset = 0;
        let restored: SpellingSpan["text"][] | undefined;
        if (this.expandedSpellings !== undefined) {
          for (let i = raw.indexOf(UNKNOWN_WORD); i !== -1; i = raw.indexOf(UNKNOWN_WORD, i + 1)) {
            const expansion = this.expandedSpellings.get(body + i);
            if (expansion === undefined) continue;
            const segment = ansiText(raw.slice(offset, i));
            decoded += segment;
            expansions ??= [];
            expansions.push(projectExpansion(expansion, value.length + decoded.length));
            decoded += UNKNOWN_WORD;
            restored ??= [];
            restored.push(segment, expansion.spelling);
            offset = i + 1;
            dynamic = true;
            split = true;
          }
        }
        const tail = ansiText(raw.slice(offset));
        value += decoded + tail;
        if (this.#at < source.length) this.#at++;
        if (script !== undefined) {
          this.#spellingSpans ??= [];
          let text: SpellingSpan["text"] = tail;
          if (restored !== undefined) {
            const parts = restored;
            parts.push(tail);
            text = () => parts.map((part) => (typeof part === "string" ? part : part())).join("");
          }
          this.#spellingSpans.push({ start: open, end: this.#at, text });
        }
      } else if (readExpansions && (process || (char === "$" && next === "("))) {
        const expansionStart = this.#at - 1;
        this.#at++;
        // A flat reading (flatCommands) steps over a `$((` as over a substitution.
        if (char === "$" && source.charAt(this.#at) === "(" && this.#flatTexts === undefined) {
          const from = this.#spellingSpans?.length ?? 0;
          const body = ++this.#at;
          const nested = this.#arithmetic(script, depth + 1);
          if (nested !== undefined) {
            // Bash's parser ends the `$((` word here, where #arithmetic ended. The arithmetic
            // reading stays, the reading bash takes where the body is arithmetic. Where bash may
            // run the body as a command substitution instead (mayRunAsCommands),
            // #commandReading also reads it as that command list, in an entry before the
            // arithmetic one at the same `at` (ShellExpansion).
            const spelling = this.#spelling(expansionStart, this.#at, from);
            const reading = this.#commandReading(body, depth);
            part(reading.runs ? "expansion" : "filled");
            expansions ??= [];
            if (reading.script !== undefined) {
              expansions.push({
                at: value.length,
                spelling,
                substitution: { script: reading.script, start: expansionStart, end: this.#at },
              });
            }
            expansions.push({
              at: value.length,
              spelling,
              ...(nested.length > 0 && {
                alternatives: [{ word: { value: "", raw: "", expansions: nested } }],
              }),
            });
            dynamic = true;
            split ||= fieldSplit();
            value += UNKNOWN_WORD;
            continue;
          }
          this.#at--;
        }
        substitute(")", expansionStart, process ? (char === ">" ? "output" : "input") : undefined);
      } else if (readExpansions && char === "`") {
        substitute("`", this.#at - 1);
      } else if (
        readExpansions &&
        !(arithmetic && quote === undefined) &&
        char === "$" &&
        next === "{"
      ) {
        const expansionStart = this.#at - 1;
        const from = this.#spellingSpans?.length ?? 0;
        this.#at++;
        if (depth >= MAX_NESTING) {
          script.opaque.push(source.slice(this.#at));
          // A flat reading reads the rest of its text again, from here.
          this.#flatTexts?.push([this.#at, source.length]);
          this.#at = source.length;
          split = true;
          break;
        }
        const list = this.#operator(LIST_PARAMETER) !== undefined;
        const vanishing =
          this.#operator(VANISHING_LIST) !== undefined ||
          this.#operator(INDIRECT_LIST) !== undefined;
        const count = this.#operator(COUNT_PARAMETER) !== undefined;
        const defaults = quote === '"' ? this.#operator(DEFAULT_OPERATOR) : undefined;
        const arms = this.#parameter(script, depth + 1, globQuoted || quote === '"', value.length);
        split ||= list || fieldSplit() || arms.some(({ word }) => word.split === true);
        // A default in double quotes whose word holds text, or a `:?` one, always gives text.
        const armText = arms[0]?.word.value.replaceAll(UNKNOWN_WORD, "") ?? "";
        const filled = defaults !== undefined && (defaults.endsWith("?") || armText !== "");
        part(vanishing ? "list" : count || filled ? "filled" : "expansion");
        alternatives ??= [];
        alternatives.push(...arms);
        expansions ??= [];
        expansions.push({
          at: value.length,
          spelling: this.#spelling(expansionStart, this.#at, from),
          alternatives: arms,
        });
        dynamic = true;
        value += UNKNOWN_WORD;
      } else if (readExpansions && char === "$" && EXPANSION_CHAR.test(next)) {
        // Only the expansion is unknown; retain literals on either side for the mention check.
        const name = this.#at;
        if (/[A-Za-z_]/.test(next)) {
          do this.#at++;
          while (/\w/.test(source.charAt(this.#at)));
          const raw = source.slice(name, this.#at);
          alternatives ??= [];
          alternatives.push({ word: { value: raw, raw } });
        } else this.#at++;
        const raw = source.slice(name - 1, this.#at);
        expansions ??= [];
        expansions.push({ at: value.length, spelling: raw });
        dynamic = true;
        split ||= next === "@" || fieldSplit();
        part(next === "@" ? "list" : /[#?$]/.test(next) ? "filled" : "expansion");
        value += UNKNOWN_WORD;
        if (quote === undefined) parameterEnd = this.#at;
      } else {
        const at = this.#at - 1;
        if (!delimiter && fieldSplit() && /[*?[{}~]/.test(char)) {
          dynamic = true;
          glob ||= char === "*" || char === "?";
          split ||= char !== "~";
        }
        // A `[` makes the word a glob only where an unquoted `]` later in the word closes it, as
        // bash's unquoted_glob_pattern_p reads the word: past escapes, quoted parts and
        // substitutions, so `[\ ]`, `[' ']` and `[$(echo a)]` close, and `[\]` and `x[` do not.
        if (!delimiter && fieldSplit()) {
          if (char === "[") bracket ??= value.length;
          else if (char === "]" && bracket !== undefined) glob = true;
        }
        if (
          char === "{" &&
          at > braceEnd &&
          vanishes &&
          readExpansions &&
          !arithmetic &&
          !parameterArm &&
          fieldSplit()
        ) {
          const brace = this.#vanishingBrace(at, depth, at === parameterEnd);
          if (brace === "word") joined = true;
          else if (brace !== undefined) braceEnd = brace;
        }
        // A `$` before a double quote opens a `$"..."` part, read as a double-quoted one. In a
        // brace expansion that can vanish, each unquoted `{`, comma or `}` is a mark of it or of
        // a brace expansion in one of its alternatives, which can all vanish, and no text.
        const mark = at <= braceEnd && quote === undefined && /[{},]/.test(char);
        if (!mark && (char !== "$" || next !== '"' || quote !== undefined))
          part(char === UNKNOWN_WORD ? "list" : "text");
        value += char;
      }
    }
    const raw = source.slice(start, this.#at);
    // An expansion after the `[` may give the `]` that closes it, and in a parameter's arm the
    // text after the expansion may: the word is then taken to be a glob.
    if (bracket !== undefined && (parameterArm || value.includes(UNKNOWN_WORD, bracket)))
      glob = true;
    const vanishingParts = vanishes && (expansions !== undefined || braceEnd >= 0);
    // Where the text sets nullglob, a word with a glob that matches nothing gives no word.
    const nullGlob = glob && this.state.nullglob === true;
    const expansionsOnly = quote === undefined && (vanishingParts || nullGlob || joined);
    const word: ShellWord & { delimiterQuoted?: boolean } = {
      value,
      raw,
      ...(!this.state.copy && { start }),
      ...((dynamic || quote !== undefined || value.includes(UNKNOWN_WORD)) && { dynamic: true }),
      ...(glob && { glob: true }),
      ...((split || quote !== undefined) && { split: true }),
      ...(expansionsOnly && { expansionsOnly: true }),
      ...(expansions !== undefined && { expansions }),
      ...(delimiter && quoted && { delimiterQuoted: true }),
      ...(alternatives !== undefined && { alternatives }),
    };
    if (!delimiter && spanStart < (this.#spellingSpans?.length ?? 0))
      word.rawForMention = this.#spelling(start, this.#at, spanStart);
    return word;
  }

  read(depth = 0, close?: ")"): ShellScript {
    const { source } = this;
    const script = emptyScript(this.state.nullglob);
    if (depth > MAX_NESTING) {
      script.opaque.push(source.slice(this.#at));
      this.#at = source.length;
      return script;
    }
    const blocks: CompoundFrame[] = [];
    const docs: HereDoc[] = [];
    const newCommand = (): ShellCommand => ({
      words: [],
      targets: [],
      inputs: [],
      stdin: undefined,
    });
    let command = newCommand();
    let commands: ShellCommand[] = [];
    let guarded = false;
    let compoundPrefix = false;
    let waitingForCommand = false;
    let conditionalTest = false;
    const hasCommand = () =>
      command.group !== undefined ||
      command.words.length + command.targets.length + command.inputs.length > 0;
    const finishCommand = () => {
      if (hasCommand()) commands.push(command);
      command = newCommand();
    };
    const currentScript = () => blocks.at(-1)?.outerCommand.group ?? script;
    const finishPipeline = (background = false) => {
      finishCommand();
      if (commands.length > 0) {
        currentScript().pipelines.push({
          commands,
          unconditional: blocks.length === 0 && !guarded && !compoundPrefix && !background,
        });
      }
      commands = [];
      compoundPrefix = false;
    };
    const startGroup = (close: string, casePhase?: CompoundFrame["casePhase"]) => {
      if (command.words.length > 0) finishPipeline();
      command.group = emptyScript(this.state.nullglob);
      if (close === ")") command.subshell = true;
      blocks.push({
        close,
        casePhase,
        outerCommand: command,
        outerStages: commands,
        outerGuarded: guarded,
        outerPrefix: compoundPrefix,
      });
      command = newCommand();
      commands = [];
      guarded = false;
      compoundPrefix = false;
      waitingForCommand = false;
    };
    const finishGroup = (block: CompoundFrame) => {
      finishPipeline();
      blocks.pop();
      command = block.outerCommand;
      commands = block.outerStages;
      guarded = block.outerGuarded;
      compoundPrefix = block.outerPrefix;
      waitingForCommand = false;
    };
    while (this.#at < source.length) {
      const char = source.charAt(this.#at);
      const next = source.charAt(this.#at + 1);
      // A conditional or compound can contain `)`.
      if (char === close && !conditionalTest && blocks.length === 0) {
        this.#at++;
        break;
      }
      if (char === " " || char === "\t" || char === "\r") {
        this.#at++;
        continue;
      }
      if (char === "\\" && next === "\n") {
        this.#at += 2;
        continue;
      }
      if (char === "#") {
        const end = source.indexOf("\n", this.#at);
        this.#at = end === -1 ? source.length : end;
        continue;
      }
      if (depth + blocks.length > MAX_NESTING) {
        currentScript().opaque.push(source.slice(this.#at));
        this.#at = source.length;
        break;
      }
      if (conditionalTest && char !== "\n") {
        const word = this.#word(currentScript(), depth);
        if (word.raw === "]]") conditionalTest = false;
        if (word.raw === "") this.#at++;
        else command.words.push(word);
        continue;
      }
      if (conditionalTest) {
        this.#at++;
        continue;
      }
      const redirect = next === "(" ? undefined : this.#operator(REDIRECT);
      if (redirect !== undefined) {
        this.#at += redirect.length;
        while (/[ \t]/.test(source.charAt(this.#at))) this.#at++;
        const [, fd = "", op = ""] = /^(\d*|\{[A-Za-z_]\w*\})(.*)$/.exec(redirect) ?? [];
        const doc = op === "<<" || op === "<<-";
        const word = this.#word(currentScript(), depth, undefined, doc);
        let input: HereInput | undefined;
        let preservesStdin = false;
        if (doc) {
          const quoted = word.delimiterQuoted === true;
          const hereDoc: HereDoc = {
            delimiter: word.value,
            stripTabs: op === "<<-",
            quoted,
            expand: !quoted,
            text: "",
          };
          docs.push(hereDoc);
          input = hereDoc;
        } else if (op === "<<<") {
          input = {
            text: word.value,
            quoted: quotedText(word.raw),
            expand: false,
            expansions: word.expansions,
          };
        } else {
          const descriptor =
            (op === ">&" || op === "<&") &&
            (word.dynamic === true || /^(?:\d+-?|-)$/.test(word.value));
          const stdout = fd === "" ? !op.startsWith("<") : /^0*1$/.test(fd);
          const target = {
            word,
            operator: op,
            // A dynamic >& operand can still expand to a filename.
            writes: stdout && (!descriptor || word.dynamic === true) && op.includes(">"),
            descriptor,
            // A `{name}` descriptor is a new one, which bash takes at 10 or above.
            fd: fd.startsWith("{") ? 10 : fd === "" ? (op.startsWith("<") ? 0 : 1) : Number(fd),
            stdout,
            // `>&file` sends stderr to the file as well, as `&>file` does.
            stderr:
              /^0*2$/.test(fd) || op.startsWith("&>") || (fd === "" && op === ">&" && !descriptor),
          };
          command.targets.push(target);
          preservesStdin = keepsReadableStdin(target);
        }
        if (input !== undefined) command.inputs.push(input);
        if (!preservesStdin && (fd === "" ? op.startsWith("<") : /^0+$/.test(fd)))
          command.stdin = input;
        waitingForCommand = false;
        continue;
      }
      const block = blocks.at(-1);
      const phase = block?.casePhase;
      const separator = this.#operator(OPERATOR);
      if (separator !== undefined) {
        this.#at += separator.length;
        if (
          separator === "(" &&
          source.charAt(this.#at) === "(" &&
          phase !== "arm" &&
          phase !== "pattern" &&
          command.targets.length === 0 &&
          command.inputs.length === 0 &&
          reservedPrefix(command.words)
        ) {
          const arithmetic = emptyScript(this.state.nullglob);
          const bodyStart = this.#at + 1;
          this.#at = bodyStart;
          const expansions = this.#arithmetic(arithmetic, depth + blocks.length);
          if (expansions !== undefined) {
            detachedExpansions({ expansions }, arithmetic.expansions);
            command.group = arithmetic;
            waitingForCommand = false;
            continue;
          }
          this.#at = bodyStart - 1;
        }
        if (block !== undefined && phase === "arm" && separator === "(") {
          block.casePhase = "pattern";
        } else if (block !== undefined && phase === "pattern" && separator === ")") {
          block.casePhase = "body";
        } else if (phase === "pattern" && separator === "|") {
          // Alternation between patterns, not a pipe between commands.
        } else if (separator === "|" || separator === "|&") {
          if (!hasCommand() && commands.length === 0)
            command.words.push({ value: UNKNOWN_WORD, raw: UNKNOWN_WORD });
          finishCommand();
          waitingForCommand = true;
        } else if (separator === "\n" && waitingForCommand) {
          // A newline after a pipe, && or || continues the same list.
          this.#readDocs(docs);
        } else if (separator === "(") {
          startGroup(")");
        } else if (separator === ")" && block?.close === ")") {
          finishGroup(block);
        } else {
          finishPipeline(separator === "&");
          if (separator === "\n") this.#readDocs(docs);
          else if (
            block !== undefined &&
            phase === "body" &&
            (separator === ";;" || separator === ";&" || separator === ";;&")
          ) {
            block.casePhase = "arm";
          }
          guarded = separator === "&&" || separator === "||" || separator === "&";
          waitingForCommand = separator === "&&" || separator === "||";
        }
        continue;
      }
      const word = this.#word(currentScript(), depth);
      if (block !== undefined && phase === "selector") {
        detachedExpansions(word, currentScript().expansions);
        block.casePhase = "in";
      } else if (block !== undefined && phase === "in" && word.raw === "in") {
        block.casePhase = "arm";
      } else if (
        command.words.length === 0 &&
        block !== undefined &&
        phase !== "pattern" &&
        word.raw === block.close
      ) {
        finishGroup(block);
      } else if (block !== undefined && (phase === "arm" || phase === "pattern")) {
        detachedExpansions(word, currentScript().expansions);
        block.casePhase = "pattern";
      } else if (command.words.length === 0 && word.raw === "case") {
        startGroup("esac", "selector");
      } else if (command.words.length === 0 && Object.hasOwn(COMPOUNDS, word.raw)) {
        const end = COMPOUNDS[word.raw];
        if (end !== undefined) startGroup(end);
      } else if (
        word.raw === "{" &&
        (command.words.length === 0 || command.words[0]?.raw === "function")
      ) {
        startGroup("}");
      } else if (command.words.length === 0 && word.raw === "[[") {
        conditionalTest = true;
        command.words.push(word);
      } else if (command.words.length === 0 && COMPOUND_SEPARATOR.test(word.raw)) {
        compoundPrefix = true;
      } else command.words.push(word);
      waitingForCommand = false;
    }
    // Keep commands already read even if the transcript cuts a compound short.
    while (blocks.length > 0) {
      const block = blocks.at(-1);
      if (block !== undefined) finishGroup(block);
    }
    finishPipeline();
    return script;
  }

  *literalWords(): Iterable<ShellWord> {
    // At the depth cutoff, only read word spellings. No expansion can re-enter the parser.
    while (this.#at < this.source.length) {
      const char = this.source.charAt(this.#at);
      if (char === "`" || WORD_END.test(char)) this.#at++;
      else yield this.#word(undefined, 0, "`");
    }
  }

  // A fragment past the nesting bound, read without the parser (scanFlatCommands): its commands,
  // each the words between two operators (OPERATOR, or a `$(`, `<(`, `>(` or backtick that opens
  // a substitution), each word read by #word, so a quoted word or a `${...}` stays one word. A
  // substitution inside a word is stepped over to its close, and its text is read the same way
  // after the fragment (#flatTexts, which grows as the reading goes). A redirection's operator
  // and target are no words of a command, but a here-string's target is the command's input, and
  // a `#` starts no comment.
  flatCommands(): FlatCommand[] {
    const texts: [number, number][] = [[this.#at, this.source.length]];
    const commands: FlatCommand[] = [];
    for (const [from, to] of texts) {
      const scanner = new Scanner(this.source.slice(0, to), undefined, this.state);
      scanner.#flatTexts = texts;
      scanner.#at = from;
      scanner.#flatRead(commands);
    }
    return commands;
  }

  #flatRead(commands: FlatCommand[]): void {
    const { source } = this;
    const script = emptyScript();
    let command: FlatCommand = { words: [], inputs: [], piped: false };
    const finish = (piped: boolean) => {
      if (command.words.length > 0) commands.push({ ...command, piped });
      command = { words: [], inputs: [], piped: false };
    };
    while (this.#at < source.length) {
      const char = source.charAt(this.#at);
      const next = source.charAt(this.#at + 1);
      const opens =
        char === "`" || ((char === "$" || char === "<" || char === ">") && next === "(");
      const redirect = opens ? undefined : this.#operator(REDIRECT);
      const separator = opens || redirect !== undefined ? undefined : this.#operator(OPERATOR);
      if (char === " " || char === "\t" || char === "\r") this.#at++;
      else if (char === "\\" && next === "\n") this.#at += 2;
      else if (opens || separator !== undefined) {
        finish(separator === "|" || separator === "|&");
        this.#at += separator?.length ?? (char === "`" ? 1 : 2);
      } else if (redirect !== undefined) {
        this.#at += redirect.length;
        while (/[ \t]/.test(source.charAt(this.#at))) this.#at++;
        const target = this.#word(script, 0);
        if (redirect.endsWith("<<<")) command.inputs.push(target);
      } else {
        const before = this.#at;
        const word = this.#word(script, 0);
        if (this.#at === before) this.#at++;
        else command.words.push(word);
      }
    }
    finish(false);
  }

  // The word at the start of the text, read as a command word is.
  commandWord(depth = 0): ShellWord {
    return this.#word(emptyScript(), depth);
  }

  hereText(depth: number): { text: string; expansions: ShellExpansion[] } {
    const expansions: ShellExpansion[] = [];
    let text = "";
    while (this.#at < this.source.length) {
      const start = this.#at;
      const char = this.source.charAt(this.#at++);
      const next = this.source.charAt(this.#at);
      if (char === "\\" && /[$`\\]/.test(next)) {
        text += next;
        this.#at++;
        continue;
      }
      if ((char === "$" && next === "(") || char === "`") {
        const from = this.#spellingSpans?.length ?? 0;
        if (char === "$") this.#at++;
        // The object reads #at for its end after the read has moved it past the close.
        const substitution = {
          script: char === "$" ? this.read(depth + 1, ")") : this.#backtick(depth),
          start,
          end: this.#at,
        };
        expansions.push({
          at: text.length,
          spelling: this.#spelling(start, this.#at, from),
          substitution,
        });
        text += UNKNOWN_WORD;
      } else {
        if (char === UNKNOWN_WORD) {
          const expansion = this.#retainSpelling(start);
          if (expansion !== undefined) expansions.push(projectExpansion(expansion, text.length));
        }
        text += char;
      }
    }
    return { text, expansions };
  }
}

function detachedExpansions(word: Pick<ShellWord, "expansions">, into: ShellScript[]): void {
  for (const { substitution, alternatives } of activeShellExpansions(word)) {
    if (substitution !== undefined) into.push(substitution.script);
    for (const { word: arm } of alternatives ?? []) detachedExpansions(arm, into);
  }
}

export function* activeShellExpansions({
  expansions,
}: Pick<ShellWord, "expansions">): Iterable<ShellExpansion> {
  if (expansions === undefined) return;
  // Keep the reader's order: top-level substitutions, then parameter arms.
  for (const expansion of expansions) if (expansion.substitution !== undefined) yield expansion;
  for (const expansion of expansions)
    if (!expansion.projected && expansion.alternatives !== undefined) yield expansion;
}

export function scanShell(
  source: string,
  depth = 0,
  expandedSpellings?: ReadonlyMap<number, ShellExpansion>,
  nullglob = false
): ShellScript {
  return new Scanner(source, expandedSpellings, scanState(source, nullglob)).read(depth);
}

export function scanLiteralShellWords(source: string): Iterable<ShellWord> {
  return new Scanner(source).literalWords();
}

/** Whether `spelling` is one shell word that can expand to no word (ShellWord's expansionsOnly),
 * by the test the shell scanner reads a command word with. */
export function canExpandToNoWord(spelling: string): boolean {
  const word = new Scanner(spelling).commandWord();
  return word.expansionsOnly === true && word.raw === spelling;
}

/** The commands of a fragment past the scanner's nesting bound (flatCommands), in a shell with
 * nullglob set where `text`, the whole shell text the fragment came from, sets it, or where the
 * shell had it set before that text (`nullglob`). */
export function scanFlatCommands(
  fragment: string,
  text = fragment,
  nullglob = false
): FlatCommand[] {
  return new Scanner(fragment, undefined, scanState(text, nullglob)).flatCommands();
}

export function scanHereExpansions(
  source: string,
  depth: number,
  expandedSpellings?: ReadonlyMap<number, ShellExpansion>,
  nullglob = false
) {
  return new Scanner(source, expandedSpellings, scanState(source, nullglob)).hereText(depth);
}
