// This scanner reads the shell surfaces the controller scorer needs. It never evaluates a word.
export const UNKNOWN_WORD = "\0";
export const SHELL_ASSIGNMENT = /^[A-Za-z_]\w*\+?=/;

export interface ShellWord {
  value: string;
  raw: string;
  // Raw spelling with lexer-recognized ANSI-C quotes decoded, computed on demand.
  rawForMention?: () => string;
  dynamic?: true;
  glob?: true;
  alternatives?: readonly WordAlternative[];
  substitutions?: readonly Substitution[];
}

interface WordAlternative {
  word: ShellWord;
  // Position of the expansion marker when this is an explicit parameter arm.
  at?: number;
}

interface Substitution {
  script: ShellScript;
  process?: "input" | "output";
}

interface AnsiSpan {
  start: number;
  end: number;
  text: string;
}

interface HereInput {
  text: string;
  quoted: boolean;
  expand: boolean;
  word?: ShellWord;
}

interface HereDoc extends HereInput {
  delimiter: string;
  stripTabs: boolean;
}

export interface ShellCommand {
  words: ShellWord[];
  targets: { word: ShellWord; writes: boolean }[];
  inputs: HereInput[];
  stdin: HereInput | undefined;
  group?: ShellScript;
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

function ansiText(source: string): string {
  return source.replace(ANSI_ESCAPE, (match, octal, hex, shortUnicode, unicode, control, char) => {
    if (control !== undefined) return String.fromCharCode(control.toUpperCase().charCodeAt(0) & 31);
    if (octal !== undefined) return String.fromCharCode(parseInt(octal, 8) & 255);
    if (hex !== undefined) return String.fromCharCode(parseInt(hex, 16));
    if (shortUnicode !== undefined || unicode !== undefined) {
      const code = parseInt(shortUnicode ?? unicode, 16);
      return code <= 0x10ffff ? String.fromCodePoint(code) : UNKNOWN_WORD;
    }
    return Object.hasOwn(ANSI_CHARACTERS, char)
      ? ANSI_CHARACTERS[char]
      : /['"?\\]/.test(char)
        ? char
        : match;
  });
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

function emptyScript(): ShellScript {
  return { pipelines: [], expansions: [], opaque: [] };
}

class Scanner {
  #at = 0;
  #ansiSpans?: AnsiSpan[];
  constructor(private readonly source: string) {}

  #operator(regex: RegExp): string | undefined {
    regex.lastIndex = this.#at;
    return regex.exec(this.source)?.[0];
  }

  #readDocs(docs: HereDoc[]): void {
    const { source } = this;
    for (const doc of docs) {
      while (this.#at < source.length) {
        let line = "";
        for (;;) {
          const end = source.indexOf("\n", this.#at);
          const part = source.slice(this.#at, end === -1 ? source.length : end);
          this.#at = end === -1 ? source.length : end + 1;
          // Quote removal on the delimiter disables the backslash-newline join in the body.
          if (doc.expand && end !== -1 && /(?:^|[^\\])(?:\\\\)*\\$/.test(part)) {
            line += part.slice(0, -1);
            continue;
          }
          line += part;
          break;
        }
        if (doc.stripTabs) line = line.replace(/^\t+/, "");
        if (line === doc.delimiter) break;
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

  #word(
    script: ShellScript | undefined,
    depth: number,
    end?: "}" | "/" | "`",
    delimiter = false,
    globQuoted = false
  ): ShellWord & { delimiterQuoted?: boolean } {
    const { source } = this;
    const start = this.#at;
    const ansiStart = this.#ansiSpans?.length ?? 0;
    let value = "";
    let quote: "'" | '"' | undefined;
    let quoted = false;
    let dynamic = false;
    let glob = false;
    let alternatives: WordAlternative[] | undefined;
    let substitutions: Substitution[] | undefined;
    const parameterArm = end === "}" || end === "/";
    const readExpansions = script !== undefined && !delimiter;
    const substitute = (close: ")" | "`", process?: Substitution["process"]) => {
      substitutions ??= [];
      substitutions.push({
        script: this.read(depth + 1, close),
        ...(process !== undefined && { process }),
      });
      dynamic = true;
      value += UNKNOWN_WORD;
    };
    while (this.#at < source.length) {
      const char = source.charAt(this.#at);
      const next = source.charAt(this.#at + 1);
      const process =
        readExpansions && quote === undefined && (char === "<" || char === ">") && next === "(";
      if (
        quote === undefined &&
        !process &&
        (char === end || (parameterArm ? char === "}" : WORD_END.test(char)))
      )
        break;
      this.#at++;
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
        const text = ansiText(source.slice(body, this.#at));
        value += text;
        if (this.#at < source.length) this.#at++;
        if (script !== undefined) {
          this.#ansiSpans ??= [];
          this.#ansiSpans.push({ start: open, end: this.#at, text });
        }
      } else if (readExpansions && (process || (char === "$" && next === "("))) {
        this.#at++;
        substitute(")", process ? (char === ">" ? "output" : "input") : undefined);
      } else if (readExpansions && char === "`") {
        substitute("`");
      } else if (readExpansions && char === "$" && next === "{") {
        this.#at++;
        if (depth >= MAX_NESTING) {
          script.opaque.push(source.slice(this.#at));
          this.#at = source.length;
          break;
        }
        alternatives ??= [];
        alternatives.push(
          ...this.#parameter(script, depth + 1, globQuoted || quote === '"', value.length)
        );
        dynamic = true;
        value += UNKNOWN_WORD;
      } else if (readExpansions && char === "$" && EXPANSION_CHAR.test(next)) {
        // Only the expansion is unknown; retain literals on either side for the mention check.
        if (/[A-Za-z_]/.test(next)) {
          const name = this.#at;
          do this.#at++;
          while (/\w/.test(source.charAt(this.#at)));
          const raw = source.slice(name, this.#at);
          alternatives ??= [];
          alternatives.push({ word: { value: raw, raw } });
        } else this.#at++;
        dynamic = true;
        value += UNKNOWN_WORD;
      } else {
        if (!delimiter && quote === undefined && !globQuoted && /[*?[{}~]/.test(char)) {
          dynamic = true;
          glob ||= GLOB_CHAR.test(char);
        }
        value += char;
      }
    }
    const raw = source.slice(start, this.#at);
    const word: ShellWord & { delimiterQuoted?: boolean } = {
      value,
      raw,
      ...((dynamic || quote !== undefined || value.includes(UNKNOWN_WORD)) && { dynamic: true }),
      ...(glob && { glob: true }),
      ...(substitutions !== undefined && { substitutions }),
      ...(delimiter && quoted && { delimiterQuoted: true }),
      ...(alternatives !== undefined && { alternatives }),
    };
    // A nested word records spans in the same source, so the enclosing word
    // keeps its entire substitution spelling, with only ANSI-C quotes decoded.
    const spans = this.#ansiSpans;
    if (!delimiter && spans !== undefined && ansiStart < spans.length) {
      const ansiEnd = spans.length;
      word.rawForMention = () => {
        let spelling = "";
        let offset = 0;
        for (let i = ansiStart; i < ansiEnd; i++) {
          const span = spans[i];
          if (span === undefined) break;
          spelling += raw.slice(offset, span.start - start) + span.text;
          offset = span.end - start;
        }
        return spelling + raw.slice(offset);
      };
    }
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
          input = { text: word.value, quoted: quotedText(word.raw), expand: false, word };
        } else {
          const descriptor = op === ">&" && /^\d+[-]?$|^-$/.test(word.value);
          const stdout = fd === "" ? !op.startsWith("<") : /^0*1$/.test(fd);
          command.targets.push({ word, writes: stdout && !descriptor && op.includes(">") });
        }
        if (input !== undefined) command.inputs.push(input);
        if (fd === "" ? op.startsWith("<") : /^0+$/.test(fd)) command.stdin = input;
        waitingForCommand = false;
        continue;
      }
      const block = blocks.at(-1);
      const phase = block?.casePhase;
      const separator = this.#operator(OPERATOR);
      if (separator !== undefined) {
        this.#at += separator.length;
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

  hereText(depth: number): { text: string; expansions: ShellScript[]; opaque: string[] } {
    const script = emptyScript();
    let text = "";
    while (this.#at < this.source.length) {
      const char = this.source.charAt(this.#at++);
      const next = this.source.charAt(this.#at);
      if (char === "\\" && /[$`\\]/.test(next)) {
        text += next;
        this.#at++;
      } else if (char === "$" && next === "(") {
        this.#at++;
        script.expansions.push(this.read(depth + 1, ")"));
        text += UNKNOWN_WORD;
      } else if (char === "`") {
        script.expansions.push(this.read(depth + 1, "`"));
        text += UNKNOWN_WORD;
      } else text += char;
    }
    return { text, expansions: script.expansions, opaque: script.opaque };
  }
}

function detachedExpansions(word: ShellWord, into: ShellScript[]): void {
  for (const substitution of word.substitutions ?? []) into.push(substitution.script);
  for (const alternative of word.alternatives ?? []) detachedExpansions(alternative.word, into);
}

export function scanShell(source: string, depth = 0): ShellScript {
  return new Scanner(source).read(depth);
}

export function scanLiteralShellWords(source: string): Iterable<ShellWord> {
  return new Scanner(source).literalWords();
}

export function scanHereExpansions(source: string, depth: number) {
  return new Scanner(source).hereText(depth);
}
