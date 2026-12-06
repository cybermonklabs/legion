// This scanner reads the shell surfaces the controller scorer needs. It never evaluates a word.
export const UNKNOWN_WORD = "\0";
export const SHELL_ASSIGNMENT = /^[A-Za-z_]\w*\+?=/;

export interface ShellWord {
  value: string;
  raw: string;
  // The original spelling, with ANSI-C escapes and pre-expanded text restored.
  rawForMention?: () => string;
  dynamic?: true;
  glob?: true;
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
}

interface SpellingSpan {
  start: number;
  end: number;
  text: string | (() => string);
}

// A command word or here-text holds one unknown character per expansion.
export interface ShellExpansion {
  at: number;
  spelling: SpellingSpan["text"];
  substitution?: Substitution;
  alternatives?: readonly WordAlternative[];
  projected?: true;
}

interface HereInput {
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
  // `stdout` marks a redirection of the command's standard output, to a file or another descriptor.
  targets: { word: ShellWord; writes: boolean; stdout?: true }[];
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
  #spellingSpans?: SpellingSpan[];
  constructor(
    private readonly source: string,
    private readonly expandedSpellings?: ReadonlyMap<number, ShellExpansion>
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

  #word(
    script: ShellScript | undefined,
    depth: number,
    end?: "}" | "/" | "`",
    delimiter = false,
    globQuoted = false
  ): ShellWord & { delimiterQuoted?: boolean } {
    const { source } = this;
    const start = this.#at;
    const spanStart = this.#spellingSpans?.length ?? 0;
    let value = "";
    let quote: "'" | '"' | undefined;
    let quoted = false;
    let dynamic = false;
    let glob = false;
    let alternatives: WordAlternative[] | undefined;
    let expansions: ShellExpansion[] | undefined;
    const parameterArm = end === "}" || end === "/";
    const readExpansions = script !== undefined && !delimiter;
    const substitute = (close: ")" | "`", start: number, process?: Substitution["process"]) => {
      const from = this.#spellingSpans?.length ?? 0;
      const substitution: Substitution = {
        script: this.read(depth + 1, close),
        ...(process !== undefined && { process }),
      };
      expansions ??= [];
      expansions.push({
        at: value.length,
        spelling: this.#spelling(start, this.#at, from),
        substitution,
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
        substitute(")", expansionStart, process ? (char === ">" ? "output" : "input") : undefined);
      } else if (readExpansions && char === "`") {
        substitute("`", this.#at - 1);
      } else if (readExpansions && char === "$" && next === "{") {
        const expansionStart = this.#at - 1;
        const from = this.#spellingSpans?.length ?? 0;
        this.#at++;
        if (depth >= MAX_NESTING) {
          script.opaque.push(source.slice(this.#at));
          this.#at = source.length;
          break;
        }
        const arms = this.#parameter(script, depth + 1, globQuoted || quote === '"', value.length);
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
          input = {
            text: word.value,
            quoted: quotedText(word.raw),
            expand: false,
            expansions: word.expansions,
          };
        } else {
          const descriptor = op === ">&" && /^\d+[-]?$|^-$/.test(word.value);
          const stdout = fd === "" ? !op.startsWith("<") : /^0*1$/.test(fd);
          command.targets.push({
            word,
            writes: stdout && !descriptor && op.includes(">"),
            ...(stdout && op.includes(">") && { stdout: true as const }),
          });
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
        const substitution = { script: this.read(depth + 1, char === "$" ? ")" : "`") };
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

export function detachedExpansions(word: Pick<ShellWord, "expansions">, into: ShellScript[]): void {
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

export const SHELL = /^(?:bash|sh|dash|ash|ksh|zsh)$/;

export function basename(word: string): string {
  return word.slice(word.lastIndexOf("/") + 1);
}

export interface ShellOperands {
  start: number;
  end: number;
}

/** The code operands a shell or `eval` in `words` runs, from `first`. With `program`, only those of
 * the shell or `eval` that `words[first]` names. */
export function shellOperands(
  words: readonly ShellWord[],
  first: number,
  program = false
): ShellOperands[] | undefined {
  if (literalWord(words[first]) === "eval") {
    const start = literalWord(words[first + 1]) === "--" ? first + 2 : first + 1;
    return start < words.length ? [{ start, end: words.length }] : undefined;
  }

  let snippets: ShellOperands[] | undefined;
  // A wrapper need not be known to the scorer. Look for literal shell names in its argv.
  for (let i = first; i < words.length; i++) {
    if (program && i > first) break;
    const name = literalWord(words[i]);
    if (name === undefined || !SHELL.test(basename(name))) continue;
    let start = i + 1;
    let readsCommand = false;
    for (; start < words.length; start++) {
      const option = literalWord(words[start]);
      if (option === "--" || option === "-") {
        start++;
        break;
      }
      if (option === "--rcfile" || option === "--init-file" || /^[+-][oO]$/.test(option ?? "")) {
        start++;
        continue;
      }
      if (option === undefined || !/^(?:--[a-z][a-z-]*|[+-][a-zA-Z]+)$/.test(option)) break;
      readsCommand ||= /^-[a-zA-Z]*c/.test(option);
    }
    if (readsCommand && start < words.length) {
      snippets ??= [];
      snippets.push({ start, end: start + 1 });
      i = start;
    } else {
      i = start - 1;
    }
  }
  return snippets;
}

export function scanShellOperands(
  words: readonly ShellWord[],
  { start, end }: ShellOperands,
  depth: number,
  reportedExpansions: ReadonlySet<ShellExpansion> | undefined
): ShellScript {
  let text = "";
  let spellings: Map<number, ShellExpansion> | undefined;
  for (let i = start; i < end; i++) {
    const word = words[i];
    if (word === undefined) continue;
    // eval joins its arguments with spaces. A shell's -c uses only one argument.
    if (i > start) text += " ";
    for (const expansion of word.expansions ?? []) {
      if (reportedExpansions?.has(expansion)) continue;
      spellings ??= new Map();
      spellings.set(text.length + expansion.at, expansion);
    }
    text += word.value;
  }
  return scanShell(text, depth, spellings);
}

/** A command a script runs, with the text it reads from here-documents, or text the scanner left
 * unread past its nesting limit. */
export type ShellRun = { argv: string[]; input: string[] } | { opaque: string };

/** Programs that never run their arguments. */
export const INERT_PROGRAM = /^(?:echo|printf|grep|egrep|fgrep|rg|man|which)$/;
// ssh options that take a value.
const SSH_VALUES = /^-[BbcDEeFIiJLlmOoPpQRSWw]$/;
const NO_OPTION = /(?!)/;

/** Wrappers that run the command their later words give: their options that take a value, those
 * that take none, and the operands before the command. */
const WRAPPERS: Readonly<Record<string, { values: RegExp; flags: RegExp; operands?: number }>> = {
  env: {
    values: /^(?:-[uC]|--unset|--chdir)$/,
    flags: /^(?:-[i0v]+|-|--ignore-environment|--null|--debug)$/,
  },
  timeout: {
    values: /^(?:-[ks]|--kill-after|--signal)$/,
    flags: /^(?:-v|--verbose|--foreground|--preserve-status)$/,
    operands: 1,
  },
  nice: { values: /^(?:-n|--adjustment)$/, flags: /^-\d+$/ },
  nohup: { values: NO_OPTION, flags: NO_OPTION },
  command: { values: NO_OPTION, flags: /^-p$/ },
  exec: { values: /^-a$/, flags: /^-[cl]+$/ },
  stdbuf: { values: /^(?:-[ioe]|--input|--output|--error)$/, flags: NO_OPTION },
  setsid: { values: NO_OPTION, flags: /^(?:-[cfw]+|--ctty|--fork|--wait)$/ },
  time: {
    values: /^(?:-[fo]|--format|--output)$/,
    flags: /^(?:-[apqv]+|--append|--portability|--quiet|--verbose)$/,
  },
};

/** Where the command that known wrappers in `words` run begins, after each wrapper's options and
 * operands. Undefined where a wrapper's word is expanded or an unknown option, such as
 * `command -v`, or where it runs no command. */
function wrappedCommand(words: readonly ShellWord[]): number | undefined {
  let at = 0;
  for (;;) {
    if (at >= words.length) return undefined;
    const program = literalWord(words[at]);
    const name = program === undefined ? "" : basename(program);
    const wrapper = Object.hasOwn(WRAPPERS, name) ? WRAPPERS[name] : undefined;
    if (!wrapper) return at;
    const { values, flags, operands = 0 } = wrapper;
    for (at++; at < words.length; at++) {
      const word = literalWord(words[at]);
      if (word === undefined) return undefined;
      if (word === "--") {
        at++;
        break;
      }
      if (name === "env" && SHELL_ASSIGNMENT.test(word)) continue;
      const equals = word.indexOf("=");
      if (values.test(word)) at++;
      else if (word.startsWith("--") && equals > 0 && values.test(word.slice(0, equals))) continue;
      else if (/^-[^-]./.test(word) && values.test(word.slice(0, 2))) continue;
      else if (flags.test(word)) continue;
      else if (word.startsWith("-") && word !== "-") return undefined;
      else break;
    }
    at += operands;
  }
}

/** The remote command an ssh invocation runs, as the remote shell reads it. */
function sshCommand(words: readonly ShellWord[]) {
  let at = 1;
  while (at < words.length) {
    const word = words[at]?.value ?? "";
    if (word === "--") {
      at++;
      break;
    }
    if (!word.startsWith("-")) break;
    at += SSH_VALUES.test(word) ? 2 : 1;
  }
  return at + 1 < words.length
    ? words
        .slice(at + 1)
        .map(({ value }) => value)
        .join(" ")
    : undefined;
}

/** Each command a script runs, in the shell's order: substitutions first, then the command, then
 * groups. Code a shell or `eval` runs, the remote command of ssh and a here-document fed to a shell
 * are read by the same scanner; nothing is expanded or run. Where `certain`, only what the script
 * certainly runs: a shell's code, ssh's command or a here-document only where that program is the
 * command, after known wrappers, which each run leaves out, and no text past the nesting limit.
 * Otherwise any program may run a shell operand, and each run is its command's whole argv. */
export function* shellRuns(script: ShellScript, certain: boolean, depth = 0): Generator<ShellRun> {
  if (!certain) for (const text of script.opaque) yield { opaque: text };
  for (const { commands } of script.pipelines) {
    for (const command of commands) {
      const substitutions: ShellScript[] = [];
      for (const holder of [
        ...command.words,
        ...command.targets.map(({ word }) => word),
        ...command.inputs,
      ])
        detachedExpansions(holder, substitutions);
      for (const substitution of substitutions) yield* shellRuns(substitution, certain, depth + 1);
      // Leading assignments and the reserved word `time` come before the command name.
      const first = command.words.findIndex(
        ({ raw }) => raw !== "time" && !SHELL_ASSIGNMENT.test(raw)
      );
      if (first >= 0)
        yield* commandRuns(command.words.slice(first), command.inputs, certain, depth);
      if (command.group) yield* shellRuns(command.group, certain, depth + 1);
    }
  }
  for (const expansion of script.expansions) yield* shellRuns(expansion, certain, depth + 1);
}

function* commandRuns(
  words: readonly ShellWord[],
  inputs: ShellCommand["inputs"],
  certain: boolean,
  depth: number
): Generator<ShellRun> {
  const start = certain ? wrappedCommand(words) : 0;
  if (start === undefined) return;
  const program = basename(literalWord(words[start]) ?? "");
  const snippets = certain
    ? program === "eval" || SHELL.test(program)
      ? shellOperands(words, start, true)
      : undefined
    : INERT_PROGRAM.test(program)
      ? undefined
      : shellOperands(words, 0);
  if (snippets) {
    for (const snippet of snippets)
      yield* shellRuns(scanShellOperands(words, snippet, depth + 1, undefined), certain, depth + 1);
    return;
  }
  const remote = program === "ssh" ? sshCommand(words.slice(start)) : undefined;
  if (remote !== undefined) {
    yield* shellRuns(scanShell(remote, depth + 1), certain, depth + 1);
    return;
  }
  // A shell reads a here-document as its commands where no operand names a script instead.
  const script =
    SHELL.test(program) &&
    (!certain || words.slice(start + 1).every((word) => /^[-+]/.test(literalWord(word) ?? "")));
  const input: string[] = [];
  for (const here of inputs) {
    const { text, expansions } = here.expand
      ? scanHereExpansions(here.text, depth, here.spellings)
      : here;
    if (!script) {
      input.push(text);
      continue;
    }
    let spellings: Map<number, ShellExpansion> | undefined = here.expand
      ? undefined
      : here.spellings;
    for (const expansion of expansions ?? []) {
      spellings ??= new Map();
      spellings.set(expansion.at, expansion);
    }
    yield* shellRuns(scanShell(text, depth + 1, spellings), certain, depth + 1);
  }
  yield { argv: words.slice(start).map(({ value }) => value), input };
}
