import path from "node:path";

// This scanner reads the shell surfaces the controller scorer needs. It never evaluates a word.
export const UNKNOWN_WORD = "\0";
export const SHELL_ASSIGNMENT = /^[A-Za-z_]\w*\+?=/;

export interface ShellWord {
  value: string;
  raw: string;
  // Where raw starts in the scanned source. A word the scanner did not read has none.
  start?: number;
  // The original spelling, with ANSI-C escapes and pre-expanded text restored.
  rawForMention?: () => string;
  dynamic?: true;
  glob?: true;
  // The shell may make the word other than exactly one argument: an unquoted expansion it splits,
  // an unquoted glob or brace, a list (`$@`, `${A[@]}`) or an indirect expansion (`${!x}`, whose x
  // may name a list) in quotes or not, an expansion read in another scan, an open quote or the
  // nesting cutoff.
  split?: true;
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
// (countArithmeticBody) has two entries at one `at`, the command reading first and the arithmetic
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
}

interface CompoundFrame {
  close: string;
  casePhase?: "selector" | "in" | "arm" | "pattern" | "body";
  outerCommand: ShellCommand;
  outerStages: ShellCommand[];
  outerGuarded: boolean;
  outerPrefix: boolean;
}

const MAX_NESTING = 48;
const REDIRECT = /(?:&>>?|[0-9]*(?:<<<|<<-?|>>|<>|>&|<&|>\||[<>]))/y;
const OPERATOR = /(?:&&|\|\||\|&|;;&|;;|;&|[;&|()\n])/y;
const WORD_END = /[ \t\r\n;&|()<>]/;
const EXPANSION_CHAR = /[\w#?*!@$-]/;
const PARAMETER_ARM = /(?:[a-zA-Z_]\w*|[0-9]+|[@*#?$!_-])(:?[-=+?]|\/[/#%]?)/y;
// A parameter whose expansion may be a word per element, in quotes too: `@`, `A[@]`, and each one
// that starts with `!`, as an indirect `!x` whose x may name a list (`x='A[@]'`) and `!prefix@`
// do. The scanner reads no value, so it takes every `!` form, `${!}` too, and a transformation
// such as `x@Q` for one.
const LIST_PARAMETER = /!|#?(?:@|[A-Za-z_]\w*(?:\[@\]|@))/y;
const GLOB_CHAR = /[*?[]/;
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

function emptyScript(): ShellScript {
  return { pipelines: [], expansions: [], opaque: [] };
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

// A word after which `case` stands at a command position (caseCommandAt).
const CASE_PREFIX = /^(?:!|\{|if|then|elif|else|while|until|do|time)$/;

// Whether the word `case` starts at `at`, in the text from `from` to `to`, at a command position:
// after the start of the text, a command separator or a parenthesis, or after a word of
// CASE_PREFIX, with blanks between.
function caseCommandAt(source: string, from: number, to: number, at: number): boolean {
  if (at + 4 > to || !source.startsWith("case", at)) return false;
  if (at + 4 < to && !WORD_END.test(source.charAt(at + 4))) return false;
  let end = at;
  while (end > from && /[ \t]/.test(source.charAt(end - 1))) end--;
  if (end === from || /[;&|()\n]/.test(source.charAt(end - 1))) return true;
  let start = end;
  while (start > from && !WORD_END.test(source.charAt(start - 1))) start--;
  return CASE_PREFIX.test(source.slice(start, end));
}

// What bash reads of a `$(( ... ))` body, the source text from `from` to `to`, to choose between
// arithmetic and a command substitution (chk_arithsub): `balanced`, whether its count of the
// body's parentheses never goes below 0 and ends at 0, and `ambiguous`, whether the body holds a
// comment or a `case` command where that count reads commands. Outside double quotes, `\` skips
// the next character, `'` skips to the next `'`, an ANSI-C `$'...'`, which bash's parser turns
// into a single-quoted string, skips to its closing `'` past each `\` escape, and every other
// parenthesis counts, also inside a backtick span or a `$(...)`. A double-quoted string is stepped
// over as skip_double_quoted steps over it: `\` skips the next character, a `$(...)` or a
// backtick span in it is one unit, a `${...}` runs to its matching `}`, and the string ends at the
// first `"` outside them. A unit ends where this scanner's own parse of that substitution ended
// (substitutionEnds); a unit the parse did not read, such as one in here-document text, ends at
// its matching `)` or closing backtick, with its own quotes, and that match reads no
// here-document inside it. A quote still open at `to` ends the count there, and nesting deeper
// than MAX_NESTING counts as unbalanced.
//
// Bash counts the body as it re-prints it after parsing, which differs from the source in two
// places: a comment is dropped, and so is a `case` pattern's optional leading `(`. So a `#` that
// starts a word, or `case` at a command position (caseCommandAt), outside quotes and backtick
// spans, at the top level of the body or in a `$(...)` this count matches by its own parentheses,
// makes the body ambiguous. Inside double quotes bash steps over a substitution whole, so the
// comments and patterns of a parsed unit reach no count. The scanner reads a body that is
// unbalanced or ambiguous as commands too (#commandReading). These rules are inferred from bash's
// source (chk_arithsub and skip_double_quoted in subst.c, parse_matched_pair in parse.y) for bash
// 5.2.37, and they err toward that second reading.
function countArithmeticBody(
  source: string,
  from: number,
  to: number,
  substitutionEnds: ReadonlyMap<number, number>
): { balanced: boolean; ambiguous: boolean } {
  let count = 0;
  let negative = false;
  let ambiguous = false;
  // Whether the top level is inside a backtick span, whose parentheses still count.
  let backtick = false;
  // What is open below the top level, innermost last: `"` for a double-quoted string, `(` for a
  // `$(` or a parenthesis inside one, `{` for a `${`, and "`" for a backtick span.
  const open: string[] = [];
  for (let i = from; i < to; i++) {
    const char = source.charAt(i);
    const next = source.charAt(i + 1);
    const frame = open.at(-1);
    // Where this count reads commands: the top level outside a backtick span, or a `$(` that it
    // matches by its own parentheses.
    const commands = frame === undefined ? !backtick : frame === "(";
    if (commands && (i === from || WORD_END.test(source.charAt(i - 1))))
      ambiguous ||= char === "#" || caseCommandAt(source, from, to, i);
    let inner: string | undefined;
    if (char === "\\") i++;
    else if (frame === "`") {
      if (char === "`") open.pop();
    } else if (frame !== undefined && (char === "`" || (char === "$" && next === "("))) {
      const end = substitutionEnds.get(i);
      if (end !== undefined) i = end - 1;
      else if (char === "`") inner = char;
      else inner = source.charAt(++i);
    } else if (frame !== undefined && char === "$" && next === "{") inner = source.charAt(++i);
    else if (frame === '"') {
      if (char === '"') open.pop();
    } else if (char === "'" || (char === "$" && next === "'")) {
      let end = char === "'" ? source.indexOf("'", i + 1) : i + 2;
      while (char === "$" && end < to && source.charAt(end) !== "'")
        end += source.charAt(end) === "\\" ? 2 : 1;
      if (end === -1 || end >= to) break;
      i = end;
    } else if (char === '"') inner = char;
    else if (frame === undefined) {
      if (char === "`") backtick = !backtick;
      else if (char === "(") count++;
      else if (char === ")") {
        count--;
        negative ||= count < 0;
      }
    } else if (frame === "(" && char === "(") inner = char;
    else if ((frame === "(" && char === ")") || (frame === "{" && char === "}")) open.pop();
    if (inner !== undefined) {
      if (open.length === MAX_NESTING) return { balanced: false, ambiguous };
      open.push(inner);
    }
  }
  return { balanced: !negative && count === 0, ambiguous };
}

class Scanner {
  #at = 0;
  #spellingSpans?: SpellingSpan[];
  // The arithmetic reads that failed, each keyed `start:close`: the position where its body
  // started and the closing backtick ("`", or "" outside backticks). A start in it is not read as
  // arithmetic again, so a failed read inside another failed read is not read again.
  #notArithmetic = new Set<string>();
  // Where each substitution this scanner read ends, by where it starts (its `$` or backtick), for
  // countArithmeticBody's units.
  #substitutionEnds = new Map<number, number>();
  constructor(
    private readonly source: string,
    private readonly expandedSpellings?: ReadonlyMap<number, ShellExpansion>,
    // Whether a `$((` body that bash may run as commands is read as them too (#commandReading).
    // The child scanner that reads such a body is built with false.
    private readonly secondReadings = true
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
    // In ${name/pattern/replacement}, the pattern and replacement are different arms.
    const arms = [
      this.#word(script, depth, operator?.startsWith("/") ? "/" : "}", false, globQuoted),
    ];
    if (operator?.startsWith("/") && this.source[this.#at] === "/") {
      this.#at++;
      arms.push(this.#word(script, depth, "}", false, globQuoted));
    }
    if (this.source[this.#at] === "}") this.#at++;
    return arms.map((word) => (operator === undefined ? { word } : { word, at }));
  }

  // Read an arithmetic body with the scanner's own word reader so ANSI-C quotes, comments inside
  // `$(...)`, and quotes inside expansions match the rest of the scanner. Outside quotes, bash
  // still counts parentheses inside `${...}` before deciding where `(( ... ))` or `$(( ... ))`
  // ends, so unquoted `${...}` stays flat here. On mismatch, roll back and let the caller fall
  // back to the subshell or command-substitution path.
  #arithmetic(script: ShellScript, depth: number, close?: "`"): ShellExpansion[] | undefined {
    const { source } = this;
    const start = this.#at;
    const key = `${start}:${close ?? ""}`;
    if (depth >= MAX_NESTING || this.#notArithmetic.has(key)) return undefined;
    const spanStart = this.#spellingSpans?.length ?? 0;
    const opaqueStart = script.opaque.length;
    const fail = (): undefined => {
      this.#at = start;
      if (this.#spellingSpans !== undefined) this.#spellingSpans.length = spanStart;
      script.opaque.length = opaqueStart;
      this.#notArithmetic.add(key);
      return undefined;
    };
    let parenDepth = 0;
    const expansions: ShellExpansion[] = [];
    while (this.#at < source.length) {
      const char = source.charAt(this.#at);
      if (char === close) return fail();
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
      const word = this.#word(script, depth, close, false, false, true);
      if (word.expansions !== undefined) expansions.push(...word.expansions);
      if (this.#at === before) this.#at++;
    }
    return fail();
  }

  // The command list bash may run for a `$((` body (countArithmeticBody): the text from `body`
  // to the `))` that #arithmetic found and #at is past. A child scanner reads it over the source
  // cut at that `))`, at the same offsets, so expandedSpellings still apply and a here-document
  // operator in the body reads no line after the word. The child makes no second reading of a
  // `$((` word it meets (secondReadings): this scanner's #arithmetic walked the same text, so such
  // a word is also a word of this scanner's walk and gets its second reading there. So no command
  // reading holds another, and the time grows polynomially with nested bodies, not exponentially.
  // Where the walk and the command list quote the text differently, as with a `'` in a comment, a
  // `$((` word that the walk never met gets its arithmetic reading alone: a known limit.
  #commandReading(body: number, depth: number): ShellScript | undefined {
    if (!this.secondReadings) return undefined;
    const close = this.#at - 2;
    const counted = countArithmeticBody(this.source, body, close, this.#substitutionEnds);
    if (counted.balanced && !counted.ambiguous) return undefined;
    const child = new Scanner(this.source.slice(0, close), this.expandedSpellings, false);
    child.#at = body;
    return child.read(depth + 1);
  }

  #word(
    script: ShellScript | undefined,
    depth: number,
    end?: "}" | "/" | "`",
    delimiter = false,
    globQuoted = false,
    arithmetic = false
  ): ShellWord & { delimiterQuoted?: boolean } {
    const { source } = this;
    const start = this.#at;
    const spanStart = this.#spellingSpans?.length ?? 0;
    let value = "";
    let quote: "'" | '"' | undefined;
    let quoted = false;
    let dynamic = false;
    let glob = false;
    let split = false;
    let alternatives: WordAlternative[] | undefined;
    let expansions: ShellExpansion[] | undefined;
    const parameterArm = end === "}" || end === "/";
    const readExpansions = script !== undefined && !delimiter;
    // Nothing quotes this place: no quote, and no double quote around the parameter arm. An
    // expansion here is field split, and a glob or a brace here expands.
    const fieldSplit = () => quote === undefined && !globQuoted;
    const substitute = (close: ")" | "`", start: number, process?: Substitution["process"]) => {
      const from = this.#spellingSpans?.length ?? 0;
      // The object reads #at for its end after this.read has moved it past the close.
      const substitution: Substitution = {
        script: this.read(depth + 1, close),
        ...(process !== undefined && { process }),
        start,
        end: this.#at,
      };
      this.#substitutionEnds.set(start, substitution.end);
      expansions ??= [];
      expansions.push({
        at: value.length,
        spelling: this.#spelling(start, this.#at, from),
        substitution,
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
        !process &&
        (char === end || (parameterArm ? char === "}" : WORD_END.test(char)))
      )
        break;
      this.#at++;
      if (
        char === UNKNOWN_WORD ||
        (char === "\\" && quote === undefined && next === UNKNOWN_WORD)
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
        quote = undefined;
      } else if (quote === "'") {
        value += char;
      } else if (char === "\\") {
        if (quote === undefined || /["$`\\\n]/.test(next)) {
          // A line continuation removes no quoted character from a heredoc delimiter.
          if (next !== "\n") {
            quoted = true;
            value += next || UNKNOWN_WORD;
          }
          if (next !== "") this.#at++;
        } else value += char;
      } else if (quote === undefined && (char === "'" || char === '"')) {
        quote = char;
        quoted = true;
      } else if (char === "$" && next === "'" && quote === undefined) {
        quoted = true;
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
        if (char === "$" && source.charAt(this.#at) === "(") {
          const from = this.#spellingSpans?.length ?? 0;
          const body = ++this.#at;
          const nested = this.#arithmetic(script, depth + 1, end === "`" ? end : undefined);
          if (nested !== undefined) {
            // Bash's parser ends the `$((` word here, where #arithmetic ended. The arithmetic
            // reading stays, the reading bash takes where the body is arithmetic. Where bash may
            // run the body as a command substitution instead (countArithmeticBody),
            // #commandReading also reads it as that command list, in an entry before the
            // arithmetic one at the same `at` (ShellExpansion).
            this.#substitutionEnds.set(expansionStart, this.#at);
            const spelling = this.#spelling(expansionStart, this.#at, from);
            const commands = this.#commandReading(body, depth);
            expansions ??= [];
            if (commands !== undefined) {
              expansions.push({
                at: value.length,
                spelling,
                substitution: { script: commands, start: expansionStart, end: this.#at },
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
          this.#at = source.length;
          split = true;
          break;
        }
        const list = this.#operator(LIST_PARAMETER) !== undefined;
        const arms = this.#parameter(script, depth + 1, globQuoted || quote === '"', value.length);
        split ||= list || fieldSplit() || arms.some(({ word }) => word.split === true);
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
        value += UNKNOWN_WORD;
      } else {
        if (!delimiter && fieldSplit() && /[*?[{}~]/.test(char)) {
          dynamic = true;
          glob ||= GLOB_CHAR.test(char);
          split ||= char !== "~";
        }
        value += char;
      }
    }
    const raw = source.slice(start, this.#at);
    const word: ShellWord & { delimiterQuoted?: boolean } = {
      value,
      raw,
      start,
      ...((dynamic || quote !== undefined || value.includes(UNKNOWN_WORD)) && { dynamic: true }),
      ...(glob && { glob: true }),
      ...((split || quote !== undefined) && { split: true }),
      ...(expansions !== undefined && { expansions }),
      ...(delimiter && quoted && { delimiterQuoted: true }),
      ...(alternatives !== undefined && { alternatives }),
    };
    if (!delimiter && spanStart < (this.#spellingSpans?.length ?? 0))
      word.rawForMention = this.#spelling(start, this.#at, spanStart);
    return word;
  }

  read(depth = 0, close?: ")" | "`"): ShellScript {
    const { source } = this;
    const script = emptyScript();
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
      command.group = emptyScript();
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
      // A conditional or compound can contain `)`, but not a closing backtick.
      if (char === close && (close === "`" || (!conditionalTest && blocks.length === 0))) {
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
        const word = this.#word(currentScript(), depth, close === "`" ? close : undefined);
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
        const [, fd = "", op = ""] = /^(\d*)(.*)$/.exec(redirect) ?? [];
        const doc = op === "<<" || op === "<<-";
        const word = this.#word(currentScript(), depth, close === "`" ? close : undefined, doc);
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
            fd: fd === "" ? (op.startsWith("<") ? 0 : 1) : Number(fd),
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
          const arithmetic = emptyScript();
          const bodyStart = this.#at + 1;
          this.#at = bodyStart;
          const expansions = this.#arithmetic(
            arithmetic,
            depth + blocks.length,
            close === "`" ? close : undefined
          );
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
      const word = this.#word(currentScript(), depth, close === "`" ? close : undefined);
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
        // The object reads #at for its end after this.read has moved it past the close.
        const substitution = {
          script: this.read(depth + 1, char === "$" ? ")" : "`"),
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
  expandedSpellings?: ReadonlyMap<number, ShellExpansion>
): ShellScript {
  return new Scanner(source, expandedSpellings).read(depth);
}

export function scanLiteralShellWords(source: string): Iterable<ShellWord> {
  return new Scanner(source).literalWords();
}

export function scanHereExpansions(
  source: string,
  depth: number,
  expandedSpellings?: ReadonlyMap<number, ShellExpansion>
) {
  return new Scanner(source, expandedSpellings).hereText(depth);
}
