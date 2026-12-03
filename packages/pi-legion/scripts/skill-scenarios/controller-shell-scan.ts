// This scanner reads the shell surfaces the controller scorer needs. It never evaluates a word.
export const UNKNOWN_WORD = "\0";
export const SHELL_ASSIGNMENT = /^[A-Za-z_]\w*\+?=/;

export interface ShellWord {
  value: string;
  raw: string;
  alternatives?: readonly string[];
}

interface HereInput {
  text: string;
  quoted: boolean;
  expand: boolean;
}

interface HereDoc extends HereInput {
  delimiter: string;
  stripTabs: boolean;
}

export interface ShellCommand {
  words: ShellWord[];
  targets: ShellWord[];
  inputs: HereInput[];
  stdin: HereInput | undefined;
}

interface Pipeline {
  commands: ShellCommand[];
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
}

const MAX_NESTING = 48;
const REDIRECT = /(?:&>>?|[0-9]*(?:<<<|<<-?|>>|<>|>&|<&|>\||[<>]))/y;
const OPERATOR = /(?:&&|\|\||\|&|;;&|;;|;&|[;&|()\n])/y;
const WORD_END = /[ \t\r\n;&|()<>]/;
const EXPANSION_CHAR = /[\w#?*!@$-]/;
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

export function plainWord(word: ShellWord | undefined): string | undefined {
  if (word === undefined || word.raw !== word.value || /[\s'"`$\\*?[\]{}~]/.test(word.raw))
    return undefined;
  return word.value;
}

function emptyScript(): ShellScript {
  return { pipelines: [], expansions: [], opaque: [] };
}

class Scanner {
  #at = 0;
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

  #substitution(script: ShellScript, close: ")" | "`", depth: number): string {
    script.expansions.push(this.read(depth + 1, close));
    return UNKNOWN_WORD;
  }

  #word(
    script: ShellScript,
    depth: number,
    end?: "}" | "`",
    delimiter = false
  ): ShellWord & { delimiterQuoted?: boolean } {
    const { source } = this;
    const start = this.#at;
    let value = "";
    let quote: "'" | '"' | undefined;
    let quoted = false;
    let alternatives: string[] | undefined;
    while (this.#at < source.length) {
      const char = source.charAt(this.#at);
      const next = source.charAt(this.#at + 1);
      const process =
        !delimiter && quote === undefined && (char === "<" || char === ">") && next === "(";
      if (quote === undefined && !process && (char === end || (end !== "}" && WORD_END.test(char))))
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
        const start = ++this.#at;
        while (this.#at < source.length && source[this.#at] !== "'") {
          this.#at += source[this.#at] === "\\" && this.#at + 1 < source.length ? 2 : 1;
        }
        value += ansiText(source.slice(start, this.#at));
        if (this.#at < source.length) this.#at++;
      } else if (!delimiter && (process || (char === "$" && next === "("))) {
        this.#at++;
        value += this.#substitution(script, ")", depth);
      } else if (!delimiter && char === "`") {
        value += this.#substitution(script, "`", depth);
      } else if (!delimiter && char === "$" && next === "{") {
        this.#at++;
        if (depth >= MAX_NESTING) {
          script.opaque.push(source.slice(this.#at));
          this.#at = source.length;
          break;
        }
        const parameter = this.#word(script, depth + 1, "}");
        if (source[this.#at] === "}") this.#at++;
        const alternative = /^[^:\s]*:[-=+]([\s\S]*)$/.exec(parameter.value)?.[1];
        if (alternative !== undefined || parameter.alternatives !== undefined) {
          alternatives ??= [];
          if (alternative !== undefined) alternatives.push(alternative);
          if (parameter.alternatives !== undefined) alternatives.push(...parameter.alternatives);
        }
        value += UNKNOWN_WORD;
      } else if (!delimiter && char === "$" && EXPANSION_CHAR.test(next)) {
        // Only the expansion is unknown; retain literals on either side for the mention check.
        if (/[A-Za-z_]/.test(next)) {
          do this.#at++;
          while (/\w/.test(source.charAt(this.#at)));
        } else this.#at++;
        value += UNKNOWN_WORD;
      } else value += char;
    }
    return {
      value,
      raw: source.slice(start, this.#at),
      ...(delimiter && quoted && { delimiterQuoted: true }),
      ...(alternatives !== undefined && { alternatives }),
    };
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
    const hasCommand = () =>
      command.words.length + command.targets.length + command.inputs.length > 0;
    const finishCommand = () => {
      if (hasCommand()) commands.push(command);
      command = newCommand();
    };
    const finishPipeline = (background = false) => {
      finishCommand();
      if (commands.length > 0) {
        script.pipelines.push({
          commands,
          unconditional:
            depth === 0 && blocks.length === 0 && !guarded && !compoundPrefix && !background,
        });
      }
      commands = [];
      compoundPrefix = false;
    };
    const startGroup = (frame: CompoundFrame) => {
      // A compound used as a pipeline stage is not an allowlisted filter.
      if (waitingForCommand && commands.length > 0)
        command.words.push({ value: UNKNOWN_WORD, raw: UNKNOWN_WORD });
      finishPipeline();
      blocks.push(frame);
    };
    while (this.#at < source.length) {
      const char = source.charAt(this.#at);
      const next = source.charAt(this.#at + 1);
      // A case pattern's `)` is inside its compound, not the end of a substitution.
      if (char === close && (close === "`" || blocks.length === 0)) {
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
      const redirect = next === "(" ? undefined : this.#operator(REDIRECT);
      if (redirect !== undefined) {
        this.#at += redirect.length;
        while (/[ \t]/.test(source.charAt(this.#at))) this.#at++;
        const [, fd = "", op = ""] = /^(\d*)(.*)$/.exec(redirect) ?? [];
        const doc = op === "<<" || op === "<<-";
        const word = this.#word(script, depth, close === "`" ? close : undefined, doc);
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
          input = { text: word.value, quoted: quotedText(word.raw), expand: false };
          if (word.alternatives !== undefined) command.targets.push({ ...word, value: "" });
        } else command.targets.push(word);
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
        } else {
          if (separator === "(") startGroup({ close: ")" });
          else {
            finishPipeline(separator === "&");
            if (separator === ")" && block?.close === ")") blocks.pop();
            else if (separator === "\n") this.#readDocs(docs);
            else if (
              block !== undefined &&
              phase === "body" &&
              (separator === ";;" || separator === ";&" || separator === ";;&")
            ) {
              block.casePhase = "arm";
            }
          }
          guarded = separator === "&&" || separator === "||" || separator === "&";
          waitingForCommand = separator === "&&" || separator === "||";
        }
        continue;
      }
      const word = this.#word(script, depth, close === "`" ? close : undefined);
      if (block !== undefined && phase === "selector") {
        block.casePhase = "in";
      } else if (block !== undefined && phase === "in" && word.raw === "in") {
        block.casePhase = "arm";
      } else if (command.words.length === 0 && phase !== "pattern" && word.raw === block?.close) {
        blocks.pop();
      } else if (block !== undefined && (phase === "arm" || phase === "pattern")) {
        // The word lexer still reads substitutions in selectors and patterns.
        block.casePhase = "pattern";
      } else if (command.words.length === 0 && word.raw === "case") {
        startGroup({ close: "esac", casePhase: "selector" });
      } else if (command.words.length === 0 && Object.hasOwn(COMPOUNDS, word.raw)) {
        const end = COMPOUNDS[word.raw];
        if (end !== undefined) blocks.push({ close: end });
      } else if (
        word.raw === "{" &&
        (command.words.length === 0 || command.words[0]?.raw === "function")
      ) {
        // In `function name { ...; }`, Bash permits no parentheses before the body.
        startGroup({ close: "}" });
      } else if (command.words.length === 0 && COMPOUND_SEPARATOR.test(word.raw)) {
        compoundPrefix = true;
      } else command.words.push(word);
      waitingForCommand = false;
    }
    finishPipeline();
    return script;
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
        text += this.#substitution(script, ")", depth);
      } else if (char === "`") {
        text += this.#substitution(script, "`", depth);
      } else text += char;
    }
    return { text, expansions: script.expansions, opaque: script.opaque };
  }
}

export function scanShell(source: string, depth = 0): ShellScript {
  return new Scanner(source).read(depth);
}

export function scanHereExpansions(source: string, depth: number) {
  return new Scanner(source).hereText(depth);
}
