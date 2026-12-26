import { readdirSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import {
  operandsOf as builtinOperands,
  commandAt,
  type EvaluatorWords,
  evaluatorNames,
  programsOf as evaluatorPrograms,
  runsText,
} from "./shell-evaluators";
import {
  parseShellFile,
  parseShellText,
  type ShellNode,
  type SourceScan,
  scanSources,
} from "./source-scan";

const evaluatorWords: EvaluatorWords<ShellNode> = {
  literal: literalWord,
  leading: leadingText,
  oneWord,
  text: (text) => ({ Parts: [{ Type: "Lit", Value: text }] }),
};

const repoRoot = join(import.meta.dir, "..", "..", "..");
/** A name whose expanded value is a credential; a name that ends in _FILE names a path instead. */
const secretName = /(?:DATABASE_URL|DSN|TOKEN|PASSWORD|SECRET|PEM|PEM_B64|SEED|_KEY)$/;
const nodes = (node: ShellNode | undefined, key: string): ShellNode[] =>
  (node?.[key] as ShellNode[] | undefined) ?? [];
const child = (node: ShellNode | undefined, key: string): ShellNode | undefined =>
  node?.[key] as ShellNode | undefined;
const value = (node: ShellNode | undefined): string => (node?.Value as string | undefined) ?? "";
const lineOf = (node: ShellNode): number => (child(node, "Pos")?.Line as number | undefined) ?? 0;
const sourceOf = (text: Buffer, node: ShellNode): string =>
  text
    .subarray(child(node, "Pos")?.Offset as number, child(node, "End")?.Offset as number)
    .toString();

/** The commands that put nothing in any process's arguments, and so are passed over: `echo`,
 *  `read`, `printf -v`, and `printf` written as the bare command word, builtins whose words stay
 *  in the shell (`command printf`, `env printf` and a path to a printf stay read). An assignment
 *  before a command (`NAME=v cmd`) and a declaration (`export`, `local`, `declare`, `typeset`,
 *  `readonly`) are no simple command in the syntax tree. Every other simple command is read, a
 *  function call, a builtin and `exec` included. */
function passedOver(
  command: string | undefined,
  option: string | undefined,
  bare: boolean
): boolean {
  return (
    command === "echo" ||
    command === "read" ||
    (command === "printf" && (bare || /^-v/.test(option ?? "")))
  );
}

/** The settings channels: the words a start gives a service's environment alone, never a
 *  process's arguments (docs/lib/source-scan.md lists them), each with the one file whose
 *  definition the doc cites. `setting_flags K=V…` (lib/rig.sh:190-194) makes each of its words a
 *  `--setting` value. `start_with_settings NAME K=V… --` (lib/rig.sh:175-183), `exec_with_env
 *  K=V… --` (packages/envoy/scripts/lib/exec-env.sh:50-56, the export at :111), `isolated_exec
 *  KEEP K=V… --` (envoy-session-delivery.sh:607-617, the export at :614) and `isolated K=V… --`
 *  (nats-callout-sessions.sh:559-568, the export at :563) export each word before their first
 *  `--`. `start_held` and `start_kept` (lib/rig.sh:222-225, :291-293) run `_held_exec`, which
 *  exports the word after each `--setting` before their first `--` (:238-247) through
 *  exec_with_env (:267). */
const channels: Readonly<Record<string, string>> = {
  setting_flags: "scripts/e2e/lib/rig.sh",
  start_with_settings: "scripts/e2e/lib/rig.sh",
  start_held: "scripts/e2e/lib/rig.sh",
  start_kept: "scripts/e2e/lib/rig.sh",
  exec_with_env: "packages/envoy/scripts/lib/exec-env.sh",
  isolated_exec: "scripts/e2e/envoy-session-delivery.sh",
  isolated: "scripts/e2e/nats-callout-sessions.sh",
};

/** The words of a command that a settings channel gives the service's environment. A command is
 *  a channel only where `cited` says the scan's one definition of its name is in the file
 *  `channels` cites. Its leading operands (the service's name, port and descriptor, or
 *  isolated_exec's KEEP) are taken by position, so one that may be no word or many (oneWord)
 *  leaves no channel. The channel ends at the command's first literal `--`, or before it at the
 *  first word that may be no word, many words or `--`, a `--setting` value included: the
 *  wrapper's settings may end there, so that word and each after it is read as any other. An
 *  exporting wrapper's word must be a setting with a literal name (literalSetting). A splice of
 *  an array is a word of the channel only where `shapeOf` says every write of the array the
 *  reader sees can put no `--` there: a list of settings for the exporting wrappers, `--setting`
 *  pairs for start_held and start_kept. */
function channelOf(
  args: readonly ShellNode[],
  literals: readonly (string | undefined)[],
  shapeOf: (array: string) => number,
  cited: (command: string) => boolean
): Set<number> {
  const words = new Set<number>();
  const command = literals[0];
  if (command === undefined || !cited(command)) return words;
  if (command === "setting_flags") {
    for (let at = 1; at < args.length; at++) words.add(at);
    return words;
  }
  const held = command === "start_held" || command === "start_kept";
  const from = held ? 4 : command === "start_with_settings" || command === "isolated_exec" ? 2 : 1;
  for (let at = 1; at < from; at++) {
    const operand = args[at];
    if (operand === undefined || !oneWord(operand)) return words;
  }
  const end = literals.indexOf("--", from);
  if (end < 0) return words;
  for (let at = from; at < end; at++) {
    const word = args[at] as ShellNode;
    const splice = wholeSplice(word);
    if (held && literals[at] === "--setting") {
      const setting = args[at + 1];
      if (at + 1 >= end || setting === undefined || !oneWord(setting)) break;
      words.add(++at);
      continue;
    }
    if (splice !== undefined && (shapeOf(splice) & (held ? pairsShape : settingsShape)) !== 0) {
      words.add(at);
      continue;
    }
    if (held) {
      if (!oneWord(word) || mayBeDashes(word)) break;
      continue;
    }
    if (!literalSetting(word)) break;
    words.add(at);
  }
  return words;
}

/** Whether bash gives a word as exactly one word: no expansion outside quotes, which splits, no
 *  expansion that gives a word of its own for each value even in quotes (manyWords), no glob
 *  character outside quotes, and no brace expansion. */
function oneWord(word: ShellNode): boolean {
  const found = tokens(word);
  if (found.some((token) => "expansion" in token && !token.quoted)) return false;
  if (expansionsIn(word).some(manyWords)) return false;
  if (found.some((token) => "char" in token && !token.quoted && /[*?[]/.test(token.char)))
    return false;
  return braces(found)?.length === 1;
}

/** Whether an expansion gives a word of its own for each value even in quotes, and so may give
 *  no word or many: `"$@"` and `"${a[@]}"` with any operator, the keys `"${!a[@]}"`, the names
 *  `"${!prefix@}"`, and an indirect `"${!x}"`, which is `"${a[@]}"` where x holds `a[@]`. A
 *  count (`"${#a[@]}"`), a `*` join and the last argument (`"${!#}"`) are one word. */
function manyWords(part: ShellNode): boolean {
  if (part.Type !== "ParamExp" || part.Length) return false;
  const name = value(child(part, "Param"));
  const index = literalWord(child(part, "Index"));
  if (part.Names !== undefined) return part.Names === "@";
  if (part.Excl) return index === undefined ? name !== "#" : index !== "*";
  return name === "@" || index === "@";
}

/** The channel shapes of an array, as a mask: a list of settings, or of `--setting` pairs. */
const settingsShape = 1;
const pairsShape = 2;

/** The shapes the words of one array assignment have. A list of settings is one whose every
 *  word is a setting with a literal name (literalSetting); a list of pairs is `--setting` and
 *  such a setting in turn. In neither can a word be `--` once bash expands it. */
function shapeOfWords(
  words: readonly ShellNode[],
  reading: Reading,
  scope: string,
  assignment: ShellNode
): number {
  let shape = 0;
  if (
    words.every(
      (word) =>
        literalSetting(word) ||
        (wholeArguments(word) && forwardedSettings(reading, scope, assignment))
    )
  )
    shape |= settingsShape;
  if (
    words.length % 2 === 0 &&
    words.every((word, at) =>
      at % 2 === 0 ? literalWord(word) === "--setting" : literalSetting(word)
    )
  )
    shape |= pairsShape;
  return shape;
}

/** A quoted whole positional list; unlike "$*", each argument remains a separate word. */
function wholeArguments(word: ShellNode): boolean {
  const parts = nodes(word, "Parts");
  const quoted =
    parts.length === 1 && parts[0]?.Type === "DblQuoted" ? nodes(parts[0], "Parts") : [];
  const part = quoted.length === 1 ? quoted[0] : undefined;
  return (
    part?.Type === "ParamExp" &&
    value(child(part, "Param")) === "@" &&
    !part.Excl &&
    !part.Length &&
    !part.Width &&
    !part.Slice &&
    !part.Repl &&
    !part.Names &&
    !part.Exp
  );
}

/** The one positional argument a quoted command word expands, if its position is literal. */
function positionalCommand(word: ShellNode): number | undefined {
  if (!oneWord(word)) return undefined;
  const pieces = tokens(word);
  const token = pieces[0];
  if (pieces.length !== 1 || token === undefined || !("expansion" in token)) return undefined;
  const part = token.expansion;
  const name = value(child(part, "Param"));
  if (
    part.Type !== "ParamExp" ||
    part.Excl ||
    part.Length ||
    part.Width ||
    part.Index ||
    part.Exp ||
    part.Slice ||
    part.Repl ||
    part.Names ||
    !/^[1-9]\d*$/.test(name)
  )
    return undefined;
  const position = Number(name);
  return Number.isSafeInteger(position) ? position : undefined;
}

/** A quoted indirect positional parameter is one word when every call names a bare variable,
 * rather than an array splice such as `array[@]`. */
function oneCallWord(reading: Reading, scope: string, word: ShellNode): boolean {
  if (oneWord(word)) return true;
  const pieces = tokens(word);
  const token = pieces[0];
  if (pieces.length !== 1 || token === undefined || !("expansion" in token) || !token.quoted)
    return false;
  const part = token.expansion;
  const position = value(child(part, "Param"));
  if (
    part.Type !== "ParamExp" ||
    !part.Excl ||
    part.Index ||
    part.Length ||
    part.Width ||
    part.Slice ||
    part.Repl ||
    part.Names ||
    !/^[1-9]\d*$/.test(position)
  )
    return false;
  const alternate = child(part, "Exp");
  if (
    alternate !== undefined &&
    (!["-", ":-"].includes(String(alternate.Op)) || child(alternate, "Word") !== undefined)
  )
    return false;
  return namedByCalls(reading, position, scope) !== undefined;
}

/** The sole shift on the path to a use, if it is an unconditional earlier statement in the same
 * sequential block. A shift inside a loop may run more than once, so it gives no fixed offset. */
function shiftBefore(definition: ShellNode, use: ShellNode): number | undefined {
  const offset = child(use, "Pos")?.Offset as number | undefined;
  if (offset === undefined) return undefined;
  const shifts: ShellNode[] = [];
  let repeated = false;
  const contains = (candidate: unknown): boolean => {
    if (typeof candidate !== "object" || candidate === null || Array.isArray(candidate))
      return false;
    const node = candidate as ShellNode;
    const begin = child(node, "Pos")?.Offset as number | undefined;
    const end = child(node, "End")?.Offset as number | undefined;
    return begin !== undefined && end !== undefined && begin <= offset && offset < end;
  };
  const visit = (value: unknown, inLoop: boolean): void => {
    if (Array.isArray(value)) {
      const at = value.findIndex(contains);
      if (at < 0) return;
      for (const previous of value.slice(0, at)) {
        const command = child(previous as ShellNode, "Cmd");
        if (command?.Type === "CallExpr" && literalWord(nodes(command, "Args")[0]) === "shift") {
          shifts.push(command);
          if (inLoop) repeated = true;
        }
      }
      visit(value[at], inLoop);
      return;
    }
    if (typeof value !== "object" || value === null || !contains(value)) return;
    const node = value as ShellNode;
    const nestedLoop =
      inLoop || ["WhileClause", "ForClause", "CStyleLoop"].includes(String(node.Type));
    for (const next of Object.values(node)) visit(next, nestedLoop);
  };
  visit(child(definition, "Body"), false);
  if (repeated || shifts.length !== 1) return undefined;
  const args = nodes(shifts[0], "Args");
  const count = args.length === 1 ? "1" : args.length === 2 ? literalWord(args[1]) : undefined;
  if (count === undefined || !/^\d+$/.test(count)) return undefined;
  const parsed = Number(count);
  return Number.isSafeInteger(parsed) ? parsed : undefined;
}

/** The literal shift before a use of a function's arguments, and every visible direct call.
 * An unknown call, position or argument move gives no proof. */
function forwardedCalls(
  reading: Reading,
  scope: string,
  assignment: ShellNode
): { calls: ShellNode[][]; skip: number } | undefined {
  if (!scope.startsWith("function ")) return undefined;
  const name = scope.slice("function ".length);
  const defs = reading.functionNodes.get(name) ?? [];
  const calls = reading.callWords.get(name) ?? [];
  const scopes = reading.callScopes.get(name) ?? [];
  if (!argumentsResolved(reading, scope)) return undefined;
  let skip = 0;
  const moves = reading.moves.get(scope) ?? 0;
  if (moves !== 0) {
    if (moves !== 1) return undefined;
    const shifted = shiftBefore(defs[0] as ShellNode, assignment);
    if (shifted === undefined) return undefined;
    skip = shifted;
  }
  if (
    !calls.every(
      (args, index) =>
        args.length >= skip &&
        args.slice(0, skip).every((word) => oneCallWord(reading, scopes[index] ?? "", word))
    )
  )
    return undefined;
  return { calls, skip };
}

/** Proves every word in the forwarded tail is a setting at every visible call. */
function forwardedSettings(reading: Reading, scope: string, assignment: ShellNode): boolean {
  const forwarded = forwardedCalls(reading, scope, assignment);
  return (
    forwarded !== undefined &&
    forwarded.calls.every((args) => args.slice(forwarded.skip).every(literalSetting))
  );
}

/** Whether a word may be `--` once bash expands it: one that holds an expansion before any text
 *  other than `-`. */
function mayBeDashes(word: ShellNode): boolean {
  for (const token of tokens(word)) {
    if ("expansion" in token) return true;
    if (token.char !== "-") return false;
  }
  return literalWord(word) === "--";
}

/** The array a word splices whole and quoted (`"${name[@]}"`), or undefined. */
function wholeSplice(word: ShellNode): string | undefined {
  const parts = nodes(word, "Parts");
  const quoted =
    parts.length === 1 && parts[0]?.Type === "DblQuoted" ? nodes(parts[0], "Parts") : [];
  const part = quoted.length === 1 ? quoted[0] : undefined;
  const index = literalWord(child(part, "Index"));
  if (part?.Type !== "ParamExp" || index !== "@") return undefined;
  if (part.Excl || part.Length || part.Width || part.Slice || part.Repl || part.Names || part.Exp)
    return undefined;
  return value(child(part, "Param"));
}

/** One character of a word's text, or one expansion, each with whether a quote or a backslash
 *  keeps it from being read as shell syntax. */
type Token =
  | { readonly char: string; readonly quoted: boolean }
  | { readonly expansion: ShellNode; readonly quoted: boolean };

/** The text bash makes of a `$'…'` quote. */
function ansiC(text: string): string {
  const named: Record<string, string> = {
    a: "\x07",
    b: "\b",
    e: "\x1b",
    E: "\x1b",
    f: "\f",
    n: "\n",
    r: "\r",
    t: "\t",
    v: "\v",
    "\\": "\\",
    "'": "'",
    '"': '"',
    "?": "?",
  };
  return text.replace(
    /\\(?:([abeEfnrtv\\'"?])|([0-7]{1,3})|x([0-9A-Fa-f]{1,2})|u([0-9A-Fa-f]{1,4})|U([0-9A-Fa-f]{1,8})|c(.))/gs,
    (whole, simple, octal, hex, short, long, control) => {
      if (simple !== undefined) return named[simple] ?? whole;
      if (octal !== undefined) return String.fromCharCode(Number.parseInt(octal, 8) & 0xff);
      if (hex !== undefined) return String.fromCharCode(Number.parseInt(hex, 16));
      if (short !== undefined || long !== undefined)
        return String.fromCodePoint(Number.parseInt(short ?? long, 16));
      return String.fromCharCode((control as string).charCodeAt(0) & 0x1f);
    }
  );
}

/** The tokens of `word` before expansion. */
function tokens(word: ShellNode, quoted = false): Token[] {
  return nodes(word, "Parts").flatMap((part): Token[] => {
    if (part.Type === "Lit") {
      const raw = value(part);
      const found: Token[] = [];
      for (let at = 0; at < raw.length; at++) {
        const char = raw[at] ?? "";
        const next = raw[at + 1];
        if (char === "\\" && next !== undefined && (!quoted || /[$`"\\\n]/.test(next))) {
          at++;
          if (next !== "\n") found.push({ char: next, quoted: true });
        } else found.push({ char, quoted });
      }
      return found;
    }
    if (part.Type === "SglQuoted")
      return [...(part.Dollar ? ansiC(value(part)) : value(part))].map((char) => ({
        char,
        quoted: true,
      }));
    if (part.Type === "DblQuoted") return tokens(part, true);
    return [{ expansion: part, quoted }];
  });
}

/** The most texts one word is read as; past it, the word is refused. */
const mostTexts = 64;
const bare = (token: Token | undefined, char: string): boolean =>
  token !== undefined && "char" in token && !token.quoted && token.char === char;

/** The texts bash makes of `text` by brace expansion (`{a,b}`, `{1..3}`), or undefined past
 *  mostTexts. A brace that is no expansion stays as it is. */
function braces(text: readonly Token[]): Token[][] | undefined {
  for (let open = 0; open < text.length; open++) {
    if (!bare(text[open], "{")) continue;
    let depth = 0;
    let close = -1;
    const commas: number[] = [];
    for (let at = open; at < text.length && close < 0; at++) {
      if (bare(text[at], "{")) depth++;
      else if (bare(text[at], "}") && --depth === 0) close = at;
      else if (depth === 1 && bare(text[at], ",")) commas.push(at);
    }
    if (close < 0) continue;
    const inner = text.slice(open + 1, close);
    const plain = inner.every((token) => "char" in token && !token.quoted)
      ? inner.map((token) => ("char" in token ? token.char : "")).join("")
      : undefined;
    const sequence = /^(-?\d+|[A-Za-z])\.\.(-?\d+|[A-Za-z])(?:\.\.-?\d+)?$/.exec(plain ?? "");
    let options: Token[][];
    if (commas.length > 0)
      options = [open, ...commas].map((from, index) =>
        text.slice(from + 1, [...commas, close][index])
      );
    else if (sequence !== null) {
      const [from, to] = [sequence[1] ?? "", sequence[2] ?? ""];
      const numeric = /^-?\d+$/.test(from) && /^-?\d+$/.test(to);
      const first = numeric ? Number(from) : from.charCodeAt(0);
      const last = numeric ? Number(to) : to.charCodeAt(0);
      if (Math.abs(last - first) >= mostTexts) return undefined;
      options = [];
      for (
        let step = first;
        first <= last ? step <= last : step >= last;
        step += first <= last ? 1 : -1
      )
        options.push(
          [...(numeric ? String(step) : String.fromCharCode(step))].map((char) => ({
            char,
            quoted: false,
          }))
        );
    } else continue;
    const expanded: Token[][] = [];
    for (const option of options) {
      const each = braces([...text.slice(0, open), ...option, ...text.slice(close + 1)]);
      if (each === undefined || expanded.push(...each) > mostTexts) return undefined;
    }
    return expanded;
  }
  return [[...text]];
}

/** Whether a word, or the word of a `${x…word}` in it, holds an `=` that is text: brace
 *  expansion makes no `=`, so a word without one gives no setting in any text it makes. */
function holdsEquals(word: ShellNode): boolean {
  return tokens(word).some((token) => {
    if ("char" in token) return token.char === "=";
    const alternate = child(child(token.expansion, "Exp"), "Word");
    return alternate !== undefined && holdsEquals(alternate);
  });
}

/** The texts a word can make, as bash makes them: each `${x…word}` as the variable or as its
 *  word, and each brace expansion expanded. Undefined past mostTexts. A word that holds no `=`
 *  (holdsEquals) is its one unexpanded text, as it gives no setting in any text. */
function texts(word: ShellNode, quoted = false): Token[][] | undefined {
  if (!holdsEquals(word)) return [tokens(word, quoted)];
  let made: Token[][] = [[]];
  for (const token of tokens(word, quoted)) {
    let options: Token[][] = [[token]];
    const alternate =
      "expansion" in token ? child(child(token.expansion, "Exp"), "Word") : undefined;
    if (alternate !== undefined) {
      const inner = texts(alternate, token.quoted);
      if (inner === undefined) return undefined;
      options = [[token], ...inner];
    }
    made = made.flatMap((before) => options.map((option) => [...before, ...option]));
    if (made.length > mostTexts) return undefined;
  }
  const expanded: Token[][] = [];
  for (const text of made) {
    const each = braces(text);
    if (each === undefined || expanded.push(...each) > mostTexts) return undefined;
  }
  return expanded;
}

/** The literal text of a word that holds no expansion, or undefined. */
function literalWord(word: ShellNode | undefined): string | undefined {
  if (word === undefined) return undefined;
  const found = tokens(word);
  return found.every((token) => "char" in token)
    ? found.map((token) => ("char" in token ? token.char : "")).join("")
    : undefined;
}

const identifierChar = (token: Token | undefined): boolean =>
  token !== undefined && "char" in token && /[A-Za-z0-9_]/.test(token.char);

/** The settings one text of a word gives: each secret-named `NAME=` whose name is literal text
 *  and whose value expands (a value written whole is in the repository already), and whether an
 *  `=` follows a name that an expansion builds, which may be any name at run time. An option's
 *  letters glued before the name (`-eNAME=`) are not part of it. In a value (`dangling`), a
 *  `NAME=` that ends the text counts too, since a later join gives it its value; and a
 *  secret-named name that an expansion follows before any `=` is `joined`, since that
 *  expansion may supply the `=`. A name that is secret-named only once upper-cased is `cased`,
 *  which `${x^^}` makes a setting, and a secret-named name that stands before such an `=` with
 *  other text between is `near`, which a replacement (`${x/ /}`) may join to it. */
function settingsOf(
  text: readonly Token[],
  dangling = false
): {
  secrets: string[];
  cased: string[];
  near: string[];
  built?: "variable" | "other";
  joined?: string;
} {
  const secrets: string[] = [];
  const cased: string[] = [];
  const near: string[] = [];
  let built: "variable" | "other" | undefined;
  let joined: string | undefined;
  const nameBefore = (at: number): { name: string; start: number; before: Token | undefined } => {
    let start = at;
    while (start > 0 && identifierChar(text[start - 1])) start--;
    const before = text[start - 1];
    let name = text
      .slice(start, at)
      .map((each) => ("char" in each ? each.char : ""))
      .join("");
    if (before !== undefined && "char" in before && before.char === "-")
      name = name.replace(/^[a-z]+(?=[A-Z_])/, "");
    return { name, start, before };
  };
  text.forEach((token, at) => {
    if ("expansion" in token) {
      const { name } = nameBefore(at);
      if (name !== "" && secretName.test(name)) joined ??= name;
      return;
    }
    if (token.char !== "=") return;
    const { name, start, before } = nameBefore(at);
    if (before !== undefined && "expansion" in before) {
      built ??= before.expansion.Type === "ParamExp" ? "variable" : "other";
      return;
    }
    const value = text.slice(at + 1);
    if (!value.some((each) => "expansion" in each) && !(dangling && value.length === 0)) return;
    if (name !== "" && secretName.test(name)) secrets.push(name);
    else if (secretName.test(name.toUpperCase())) cased.push(name.toUpperCase());
    for (let end = start; end > 0; ) {
      const run = nameBefore(end);
      if (run.name !== "" && secretName.test(run.name)) near.push(run.name);
      end = run.start === end ? end - 1 : run.start;
    }
  });
  return { secrets, cased, near, built, joined };
}

/** What a variable, an array or a function's arguments may hold: the secret-named settings, the
 *  names that upper-casing makes secret-named (`cased`), the secret-named names that end a word
 *  or stand before a later `=` (`tails`), which a join or a replacement may make a setting, the
 *  words the reader cannot read, and whether a word of it names a program that runs text as shell
 *  (`runs`: bash, sh, eval, trap, mapfile, xargs), so that a command whose command word expands
 *  it may run text the reader cannot read. */
interface Taint {
  names: Set<string>;
  cased: Set<string>;
  tails: Set<string>;
  unread: Set<string>;
  runs: boolean;
}
const clean = (): Taint => ({
  names: new Set(),
  cased: new Set(),
  tails: new Set(),
  unread: new Set(),
  runs: false,
});
const tainted = (taint: Taint): boolean =>
  taint.names.size > 0 || taint.cased.size > 0 || taint.tails.size > 0 || taint.unread.size > 0;

/** Adds `from` to `into`; answers whether `into` changed. */
function absorb(into: Taint, from: Taint): boolean {
  const sizes = (taint: Taint): number =>
    taint.names.size + taint.cased.size + taint.tails.size + taint.unread.size;
  const size = sizes(into);
  for (const name of from.names) into.names.add(name);
  for (const name of from.cased) into.cased.add(name);
  for (const name of from.tails) into.tails.add(name);
  for (const piece of from.unread) into.unread.add(piece);
  const runs = into.runs || from.runs;
  const changed = size !== sizes(into) || runs !== into.runs;
  into.runs = runs;
  return changed;
}

/** One piece of shell text the reader reads: a scanned file, or a command string that a command
 *  of one hands the shell, with the line its text starts on. */
interface Unit {
  file: string;
  text: Buffer;
  tree: ShellNode;
  line: number;
  /** The function whose arguments `$@` is at the unit's top: a script's own, or a `-c` string's. */
  scope: string;
  /** Scope that runs this literal command string; absent on a file's own unit. */
  owner?: string;
}

/** A source of standard input that encloses a command: a statement whose redirects reach it, or
 *  the left side of a pipe that it stands on the right of. */
type Input = { readonly redirects?: ShellNode; readonly pipe?: ShellNode };

/** Each node of a unit with the function it stands in (the unit's scope at its top) and the
 *  inputs that enclose it. A function's body is walked with none: its callers give its input. */
function commandsOf(
  unit: Unit,
  visit: (node: ShellNode, scope: string, input: readonly Input[]) => void
): void {
  const walk = (node: unknown, scope: string, input: readonly Input[]): void => {
    if (Array.isArray(node)) {
      for (const each of node) walk(each, scope, input);
      return;
    }
    if (typeof node !== "object" || node === null) return;
    const shell = node as ShellNode;
    if (shell.Type === "FuncDecl") {
      visit(shell, scope, input);
      walk(child(shell, "Body"), `function ${value(child(shell, "Name"))}`, []);
      return;
    }
    if ("Pos" in shell) visit(shell, scope, input);
    if (shell.Type === "BinaryCmd" && (shell.Op === "|" || shell.Op === "|&")) {
      walk(child(shell, "X"), scope, input);
      walk(child(shell, "Y"), scope, [...input, { pipe: child(shell, "X") as ShellNode }]);
      return;
    }
    const inner =
      "Cmd" in shell && nodes(shell, "Redirs").length > 0
        ? [...input, { redirects: shell }]
        : input;
    for (const each of Object.values(shell)) if (typeof each === "object") walk(each, scope, inner);
  };
  walk(unit.tree, unit.scope, []);
}

/** What the reader knows of one script and its sourced files, as one namespace: a library's
 *  function writes its caller's variables. A variable declared `local` is its function's own. */
interface Reading {
  variables: Map<string, Taint>;
  /** A nameref with a literal target is that target; one without is unread. */
  aliases: Map<string, string | undefined>;
  /** Every definition of each function, with its file; repeated definitions stay repeated. */
  functions: Map<string, string[]>;
  /** Syntax of each definition and each direct call, for bounded forwarding proofs. */
  functionNodes: Map<string, ShellNode[]>;
  callWords: Map<string, ShellNode[][]>;
  callScopes: Map<string, string[]>;
  /** Number of positional argument moves in each function. */
  moves: Map<string, number>;
  locals: Map<string, Set<string>>;
  /** The channel shapes (channelOf) every write of an array that the reader sees leaves it. */
  shapes: Map<string, number>;
  /** For each command name, each simple command that runs it by that literal word: the
   *  variable name each of its arguments gives as literal text, by position from `$1`, and
   *  undefined for one that is not, or that stands past a word that may make no word or many. */
  calls: Map<string, (string | undefined)[][]>;
  /** The functions (by scope) that move their own arguments, by `shift` or `set`. */
  moved: Set<string>;
  /** The literal text of every word of a scanned unit but the command word of a simple
   *  command: a function named there may run with arguments the reader does not see. */
  mentioned: Set<string>;
  refused: Map<string, string[]>;
  reachable: Set<string>;
  /** The source context's units, for proofs that need top-level declarations. */
  units: readonly Unit[];
}

/** The shapes of `array` as `scope` reads it (Reading.shapes); none for an array the reader sees
 *  no write of, or a nameref whose target it cannot name. */
function shapeOf(reading: Reading, array: string, scope: string): number {
  const key = resolved(reading, array, scope);
  return key === undefined ? 0 : (reading.shapes.get(key) ?? 0);
}

/** Whether `command` is a settings channel here: the scan's one definition of the name is in the
 *  file that `channels` cites, so a scanned function of the same name elsewhere ends it. */
function citedChannel(reading: Reading, command: string): boolean {
  const files = reading.functions.get(command);
  return files?.length === 1 && files[0] === channels[command];
}

/** Whether a word is one setting with a literal name, however bash expands it: `NAME=` in text
 *  first, and one word (oneWord), which no split, glob, brace or quoted `@` splice makes into
 *  none or many. */
function literalSetting(word: ShellNode): boolean {
  return /^[A-Za-z_][A-Za-z0-9_]*=/.test(leadingText(word)) && oneWord(word);
}

/** The key of a variable as `scope` reads it: a function's own for a local, else the global
 *  name. An argument list (`function f`, `script file`, `string file:line`) is its own key, and so
 *  is each position of a function's arguments (`function f#2`, and `function f#*` for a word no
 *  call places; positionsRead). */
function keyOf(reading: Reading, name: string, scope: string): string {
  return reading.locals.get(scope)?.has(name) ? `${scope}:${name}` : name;
}

/** The key a name reaches through its namerefs, or undefined through one whose target the
 *  reader cannot name. */
function resolved(reading: Reading, name: string, scope: string): string | undefined {
  let target: string | undefined = / /.test(name) ? name : keyOf(reading, name, scope);
  for (let hops = 0; hops < 8 && target !== undefined && reading.aliases.has(target); hops++)
    target = reading.aliases.get(target);
  return target;
}

/** A variable's taint, through its nameref. */
function taintOf(reading: Reading, name: string, scope = ""): Taint {
  const target = resolved(reading, name, scope);
  if (target === undefined) return { ...clean(), unread: new Set([`$${name}`]) };
  const known = reading.variables.get(target);
  if (known !== undefined) return known;
  const found = clean();
  reading.variables.set(target, found);
  return found;
}

/** The variable an expansion reads: its name, `scope` for an argument (`${!#}`, the last one,
 *  included), or undefined where it names none by itself: an indirect `${!x}` (readsOf names the
 *  one a function's own argument holds where every call names it), `$_`, which every command
 *  writes, and BASH_REMATCH, which the last `[[ … =~ … ]]` the shell ran wrote, in whichever
 *  function that was. Null for one that reads no value: a count, the names of keys, the attributes
 *  (`@a`), or `${x:+word}`, whose word is read as a text of its own. */
function expanded(part: ShellNode, scope: string): string | null | undefined {
  if (part.Type !== "ParamExp") return null;
  const name = value(child(part, "Param"));
  const index = literalWord(child(part, "Index"));
  const exp = child(part, "Exp");
  const op = exp?.Op;
  if (part.Length || part.Names || op === "+" || op === ":+") return null;
  if (op === "@" && literalWord(child(exp, "Word")) === "a") return null;
  if (part.Excl && name === "#") return scope;
  if (part.Excl) return index === "@" || index === "*" ? null : undefined;
  if (name === "@" || name === "*" || /^\d+$/.test(name)) return scope;
  if (name === "#" || name === "?" || name === "$" || name === "!" || name === "-") return null;
  if (name === "_" || name === "BASH_REMATCH") return undefined;
  return name;
}

/** What a word gives a process's arguments, or a variable it is written to: each secret-named
 *  setting, with the expansion that carries it (`through`), the secret-named names that end one
 *  of its texts (`tails`), and each piece the reader cannot read, with why. A piece is the whole
 *  word (`whole`), named after its command, or one expansion of it; one that a variable or a
 *  substitution brings names the words it brings (`from`). */
interface WordReading {
  found: { name: string; through?: string }[];
  cased: string[];
  tails: string[];
  unread: { text: string; why: string; whole?: boolean; from?: string[] }[];
  runs: boolean;
}

/** The variables an expansion reads (expanded): one by its name; a function's own arguments by
 *  the positions it reads, where the reader places them (positionsRead); or, for an indirect
 *  expansion of a function's own argument (`${!1}`), the variable each call of that function
 *  names there (namedByCalls). Null for one that reads no value; undefined where the reader
 *  cannot name it. */
function readsOf(reading: Reading, part: ShellNode, scope: string): string[] | null | undefined {
  const name = expanded(part, scope);
  if (name === null) return null;
  if (name === scope) return positionsRead(reading, part, scope) ?? [name];
  if (name !== undefined) return [name];
  if (!part.Excl || child(part, "Index") !== undefined) return undefined;
  return namedByCalls(reading, value(child(part, "Param")), scope);
}

/** The arguments an expansion of a function's own arguments reads, by position, as the keys a
 *  call writes them under (writes): `$N` reads the words the calls place at N, and `${@:K}` or
 *  `${*:K}` those they place at K or past it; each also reads every word a call could not place
 *  (`#*`), one at or past a word that may make no word or many. Undefined, so that the expansion
 *  reads every argument as one, for `$@`, `$*`, the last argument (`${!#}`), a slice whose offset
 *  is no literal number above 0, and a function that moves its arguments (`shift`, `set`). */
function positionsRead(reading: Reading, part: ShellNode, scope: string): string[] | undefined {
  if (!scope.startsWith("function ") || reading.moved.has(scope) || part.Excl) return undefined;
  const param = value(child(part, "Param"));
  if (/^[1-9]\d*$/.test(param)) return [`${scope}#${param}`, `${scope}#*`];
  const offset = literalWord(child(child(part, "Slice"), "Offset"));
  if ((param !== "@" && param !== "*") || offset === undefined || !/^[1-9]\d*$/.test(offset))
    return undefined;
  const calls = reading.calls.get(scope.slice("function ".length)) ?? [];
  const most = Math.max(0, ...calls.map((call) => call.length));
  const keys = [`${scope}#*`];
  for (let at = Number(offset); at <= most; at++) keys.push(`${scope}#${at}`);
  return keys;
}

/** The variable a function's argument `position` names, where bash names the same one at every
 *  call the reader sees, so that `${!N}` reads it: each call that runs the function by its name
 *  gives that argument as a variable's name in literal text, and no word before it may make no
 *  word or many; the function moves no argument (`shift`, `set`); and the function's name is no
 *  other word of the scan, so no command the reader cannot place (`"$@"`, a variable command
 *  word, a trap's text) runs it with other arguments. The answer is the names the calls give,
 *  read as `$NAME` is, so a setting or an unread word that one of them carries is named through
 *  `${!N}`. Undefined where any of this fails, or where no call is seen. */
function namedByCalls(reading: Reading, position: string, scope: string): string[] | undefined {
  if (!/^[1-9]\d*$/.test(position)) return undefined;
  if (!scope.startsWith("function ") || reading.moved.has(scope)) return undefined;
  const name = scope.slice("function ".length);
  if (!argumentsResolved(reading, scope)) return undefined;
  const calls = reading.calls.get(name) ?? [];
  const names = new Set<string>();
  for (const call of calls) {
    const named = call[Number(position) - 1];
    if (named === undefined) return undefined;
    names.add(named);
  }
  return [...names];
}

/** Whether a function's own arguments are known from its callers: the group holds exactly one
 *  definition of it, every literal call is in a scope the reader reads, and no other word names
 *  it. Where that proof fails, a command or indirect name built from its arguments stays unread. */
function argumentsResolved(reading: Reading, scope: string): boolean {
  if (!scope.startsWith("function ")) return false;
  const name = scope.slice("function ".length);
  return (
    (reading.functions.get(name)?.length ?? 0) === 1 &&
    (reading.calls.get(name)?.length ?? 0) > 0 &&
    !reading.mentioned.has(name) &&
    (reading.callScopes.get(name) ?? []).every((caller) => reading.reachable.has(caller))
  );
}

/** Whether a word reads its function's own arguments directly: `$N`, `$@`, `$*`, `${!#}`. An
 *  indirect `${!N}` is not one: namedByCalls gives it no name where the arguments are not known,
 *  so it is refused as an expansion this reader cannot name. */
function readsOwnArguments(word: ShellNode, scope: string): boolean {
  if (!scope.startsWith("function ")) return false;
  return expansionsIn(word).some(
    (part) => part.Type === "ParamExp" && expanded(part, scope) === scope
  );
}

/** The taint of each variable `names` holds, as one: the variable's own for one name. */
function taintOfNames(reading: Reading, names: readonly string[], scope: string): Taint {
  if (names.length === 1) return taintOf(reading, names[0] as string, scope);
  const taint = clean();
  for (const name of names) absorb(taint, taintOf(reading, name, scope));
  return taint;
}

/** A variable's taint where an expansion reads one the reader can name, else undefined. */
function taintAt(reading: Reading, token: Token | undefined, scope: string): Taint | undefined {
  if (token === undefined || !("expansion" in token)) return undefined;
  const names = readsOf(reading, token.expansion, scope);
  return names ? taintOfNames(reading, names, scope) : undefined;
}

/** The one word reader: what each text of a word gives (settingsOf), what each expansion it
 *  holds reads, and what the commands of a substitution in it print, which the reader takes as
 *  their words. Both a command's arguments (readCommand) and every write read words here. An
 *  operator that rewrites a value is read where the rewrite is known: lower-casing (`,,`, `@L`)
 *  and `@Q`, `@K`, `@k` keep the variable's settings, upper-casing (`^^`, `@U`, `@u`) adds the
 *  names it makes secret-named, `@A` gives a secret-named variable's own `NAME=`, and a
 *  replacement's word is read as a word. `@P`, which runs its text as eval does, `@E`, which
 *  decodes escapes, and a replacement whose text holds an `=` are refused. A secret-named name
 *  that ends a variable's words, or stands before a later `=` (`tails`), is refused where another
 *  expansion follows it, where a `[*]` or `$*` joins those words with IFS's first character, or
 *  where a replacement rewrites them, since each may supply or join its `=`. `inValue` reads the
 *  word as a value that a later join may extend (settingsOf). */
function readWord(
  reading: Reading,
  unit: Unit,
  word: ShellNode,
  scope: string,
  inValue: boolean
): WordReading {
  const result: WordReading = { found: [], cased: [], tails: [], unread: [], runs: false };
  const source = sourceOf(unit.text, word);
  const joinedAt = (name: string): void => {
    result.unread.push({
      text: source,
      why: `a secret-named name (${name}) that an expansion follows, which may supply its \`=\``,
      whole: true,
    });
  };
  const each = texts(word);
  if (each === undefined)
    result.unread.push({
      text: source,
      why: "a word with more texts than this reader reads",
      whole: true,
    });
  for (const text of each ?? []) {
    const { secrets, cased, near, built, joined } = settingsOf(text, inValue);
    for (const name of secrets) result.found.push({ name });
    result.cased.push(...cased);
    result.tails.push(...near);
    if (built !== undefined)
      result.unread.push({
        text: source,
        why:
          built === "variable"
            ? "a setting whose name is a variable, known only at run time"
            : "a setting whose name this reader does not read exactly",
        whole: true,
      });
    if (joined !== undefined) joinedAt(joined);
    text.forEach((token, at) => {
      const before = taintAt(reading, text[at - 1], scope);
      if ("expansion" in token && before !== undefined)
        for (const name of before.tails) joinedAt(name);
    });
    // The name that ends this text: literal, or the last expansion's own.
    let start = text.length;
    while (start > 0 && identifierChar(text[start - 1])) start--;
    const tail = text
      .slice(start)
      .map((token) => ("char" in token ? token.char : ""))
      .join("");
    if (secretName.test(tail)) result.tails.push(tail);
    if (start === text.length)
      result.tails.push(...(taintAt(reading, text.at(-1), scope)?.tails ?? []));
    const literal = text.every((token) => "char" in token)
      ? text.map((token) => ("char" in token ? token.char : "")).join("")
      : undefined;
    if (literal !== undefined && runsText(literal)) result.runs = true;
  }
  const carried = (taint: Taint, spliced: string, label: string, why: string): void => {
    for (const name of taint.names) result.found.push({ name, through: spliced });
    result.cased.push(...taint.cased);
    if (taint.runs) result.runs = true;
    if (taint.unread.size > 0) result.unread.push({ text: label, why, from: [...taint.unread] });
  };
  for (const part of expansionsIn(word)) {
    const spliced = sourceOf(unit.text, part);
    const piece = `"${spliced}"`;
    if (part.Type === "CmdSubst" || part.Type === "ProcSubst") {
      const inner = clean();
      for (const each of wordsOf(part)) absorb(inner, taintOfWord(reading, unit, each, scope));
      // What a substitution prints is not its words, so they name no program it gives.
      carried(
        { ...inner, runs: false },
        spliced,
        JSON.stringify(spliced),
        "a substitution whose words come at run time"
      );
      continue;
    }
    if (part.Type !== "ParamExp") continue;
    const exp = child(part, "Exp");
    const op = String(exp?.Op ?? "");
    const letter = op === "@" ? literalWord(child(exp, "Word")) : undefined;
    if (letter === "P") {
      result.unread.push({
        text: piece,
        why: "a prompt expansion, which runs its text as eval does",
      });
      continue;
    }
    if (letter === "E") {
      result.unread.push({
        text: piece,
        why: "an escape decoding, which may write an `=` into the value",
      });
      continue;
    }
    const replacement = child(child(part, "Repl"), "With");
    if (replacement !== undefined && holdsEquals(replacement)) {
      result.unread.push({ text: piece, why: "a replacement that writes an `=` into the value" });
      continue;
    }
    if (replacement !== undefined) {
      const replaced = taintOfWord(reading, unit, replacement, scope);
      result.tails.push(...replaced.tails);
      carried(replaced, spliced, piece, "a replacement whose words come at run time");
    }
    const names = readsOf(reading, part, scope);
    if (names === null) continue;
    if (names === undefined) {
      result.unread.push({
        text: piece,
        why: "an expansion whose variable this reader cannot name",
      });
      continue;
    }
    // `${NAME@A}` is the assignment `NAME='value'`: a secret-named NAME gives that setting.
    if (letter === "A")
      for (const name of names)
        if (secretName.test(name)) result.found.push({ name, through: spliced });
    const taint = taintOfNames(reading, names, scope);
    if (child(part, "Repl") !== undefined && taint.tails.size > 0)
      result.unread.push({
        text: piece,
        why: `a replacement that may join a secret-named name (${[...taint.tails].join(" ")}) to an \`=\``,
      });
    if (["^", "^^"].includes(op) || ["U", "u"].includes(letter ?? ""))
      for (const named of taint.cased) result.found.push({ name: named, through: spliced });
    carried(taint, spliced, piece, "an array whose words come at run time");
    const joins = literalWord(child(part, "Index")) === "*" || value(child(part, "Param")) === "*";
    if (joins && taint.tails.size > 0)
      result.unread.push({
        text: piece,
        why: `a join by IFS's first character after a secret-named name (${[...taint.tails].join(" ")}), which may supply its \`=\``,
      });
  }
  return result;
}

/** A word as a value: what readWord finds, as one taint. */
function taintOfWord(reading: Reading, unit: Unit, word: ShellNode, scope: string): Taint {
  const read = readWord(reading, unit, word, scope, true);
  return {
    names: new Set(read.found.map(({ name }) => name)),
    cased: new Set(read.cased),
    tails: new Set(read.tails),
    unread: new Set(read.unread.flatMap(({ text, from }) => from ?? [text])),
    runs: read.runs,
  };
}

/** Each expansion of a word, those in quotes and in a `${x…word}`'s word included, but not those
 *  in the commands of a substitution, which are words of their own. */
function expansionsIn(word: ShellNode): ShellNode[] {
  return nodes(word, "Parts").flatMap((part): ShellNode[] => {
    if (part.Type === "Lit" || part.Type === "SglQuoted") return [];
    if (part.Type === "DblQuoted") return expansionsIn(part);
    const alternate = child(child(part, "Exp"), "Word");
    return [part, ...(alternate === undefined ? [] : expansionsIn(alternate))];
  });
}

/** Every word of the simple commands and assignments under `node`. */
function wordsOf(node: ShellNode): ShellNode[] {
  const found: ShellNode[] = [];
  const walk = (each: unknown): void => {
    if (Array.isArray(each)) for (const item of each) walk(item);
    else if (typeof each === "object" && each !== null) {
      const shell = each as ShellNode;
      if (shell.Parts !== undefined && shell.Type === undefined) found.push(shell);
      for (const inner of Object.values(shell)) if (typeof inner === "object") walk(inner);
    }
  };
  walk(nodes(node, "Stmts"));
  return found;
}

/** The words of an array assignment, as one taint. */
function taintOfArray(
  reading: Reading,
  unit: Unit,
  words: readonly ShellNode[],
  scope: string
): Taint {
  const taint = clean();
  for (const word of words) absorb(taint, taintOfWord(reading, unit, word, scope));
  return taint;
}

/** What feeds a command's standard input that the reader sees: its own redirects and those of
 *  each statement that encloses it (a here-string, a heredoc, a file or a process substitution),
 *  the words of the commands on the left of each pipe that it stands on the right of, and, in a
 *  function, what the function's callers feed it (`stdin function NAME`, written by writes). */
function inputOf(
  reading: Reading,
  unit: Unit,
  statement: ShellNode,
  scope: string,
  input: readonly Input[]
): Taint {
  const taint = clean();
  const redirected = (each: ShellNode): void => {
    for (const redirect of nodes(each, "Redirs")) {
      const op = String(redirect.Op ?? "");
      const word = child(redirect, "Word");
      const heredoc = child(redirect, "Hdoc");
      if ((op === "<<<" || op === "<") && word !== undefined)
        absorb(taint, taintOfWord(reading, unit, word, scope));
      if (heredoc !== undefined) absorb(taint, taintOfWord(reading, unit, heredoc, scope));
    }
  };
  redirected(statement);
  for (const { redirects, pipe } of input) {
    if (redirects !== undefined) redirected(redirects);
    if (pipe !== undefined)
      for (const word of wordsOf({ Stmts: [pipe] } as ShellNode))
        absorb(taint, taintOfWord(reading, unit, word, scope));
  }
  if (scope.startsWith("function ")) absorb(taint, taintOf(reading, `stdin ${scope}`));
  return taint;
}

const validTarget = /^([A-Za-z_][A-Za-z0-9_]*)(\[.*\])?$/;

/** A declaration's quoted word that bash reads as an assignment (`declare 'NAME+=(…)'`), and
 *  its name: bash parses its text again, so the reader reads that text as a unit (unitsOf). */
const declaredAssignment = /^([A-Za-z_][A-Za-z0-9_]*)(?:\[[^\]]*\])?\+?=/;

/** The text of a word before its first expansion. */
function leadingText(word: ShellNode): string {
  let lead = "";
  for (const token of tokens(word)) {
    if ("expansion" in token) break;
    lead += token.char;
  }
  return lead;
}

function programsOf(args: readonly ShellNode[]) {
  return evaluatorPrograms(args, evaluatorWords);
}

/** Every write of one statement that the reader sees, into `reading`: an assignment, before a
 *  command or in a declaration; a nameref; a `for` variable; `${x:=word}` and `${x=word}`;
 *  `printf -v`, `read`, `mapfile` and `readarray` from their input (inputOf); `setting_flags`;
 *  `set --`; and the arguments and the input a call gives a function of the scan. A write whose
 *  target name the reader cannot read, of a tainted value, is refused by name, and so is a
 *  coproc of a simple command, which shfmt reads with its settings as assignments before its
 *  command. Each write also leaves its array the shapes its words have (shapeOfWords): a call of
 *  the cited `setting_flags` gives that array `--setting` pairs, and stands for the writes of its
 *  own body; every other write but a literal array assignment gives it none. Answers whether a
 *  taint or a shape changed. */
function writes(
  reading: Reading,
  unit: Unit,
  node: ShellNode,
  scope: string,
  input: readonly Input[]
): boolean {
  let changed = false;
  const at = `${unit.file}:${unit.line + lineOf(node)}`;
  const refuse = (why: string): void => {
    const known = reading.refused.get(at) ?? [];
    if (!known.includes(why)) reading.refused.set(at, [...known, why]);
  };
  const write = (name: string, taint: Taint, shape = 0): void => {
    const key = resolved(reading, name, scope);
    if (key === undefined) {
      if (tainted(taint))
        refuse(
          `${name}: a write through a nameref whose target this reader cannot name, of a tainted value`
        );
      return;
    }
    if (absorb(taintOf(reading, name, scope), taint)) changed = true;
    if (
      name === "setting_flags" &&
      scope === "function setting_flags" &&
      citedChannel(reading, name)
    )
      return;
    const now = (reading.shapes.get(key) ?? settingsShape | pairsShape) & shape;
    if (reading.shapes.get(key) !== now) {
      reading.shapes.set(key, now);
      changed = true;
    }
  };
  const assign = (assignment: ShellNode): void => {
    const name = value(child(assignment, "Name"));
    const array = child(assignment, "Array");
    const words = nodes(array, "Elems").flatMap((elem) => {
      const element = child(elem, "Value");
      return element === undefined ? [] : [element];
    });
    if (array !== undefined)
      write(
        name,
        taintOfArray(reading, unit, words, scope),
        shapeOfWords(words, reading, scope, node)
      );
    const scalar = child(assignment, "Value");
    if (scalar !== undefined) write(name, taintOfWord(reading, unit, scalar, scope));
  };
  if (node.Type === "CallExpr") for (const assignment of nodes(node, "Assigns")) assign(assignment);
  if (node.Type === "DeclClause") {
    const flags = nodes(node, "Args").flatMap((arg) =>
      arg.Name === undefined ? [literalWord(child(arg, "Value")) ?? ""] : []
    );
    // `-n` makes a nameref only for declare, local and typeset: `export -n` takes the export away.
    // An option word the reader cannot read may be `-n`, so each name it declares may be a
    // nameref whose target the reader cannot name.
    const declares = ["declare", "local", "typeset"].includes(value(child(node, "Variant")));
    const nameref = declares && flags.some((flag) => /^-[A-Za-z]*n/.test(flag));
    const maybeNameref =
      declares &&
      nodes(node, "Args").some((arg) => {
        const word = child(arg, "Value");
        return (
          arg.Name === undefined &&
          word !== undefined &&
          literalWord(word) === undefined &&
          mayBeDashes(word)
        );
      });
    const unknownTarget = (key: string): void => {
      if (reading.aliases.has(key) && reading.aliases.get(key) === undefined) return;
      reading.aliases.set(key, undefined);
      changed = true;
    };
    for (const arg of nodes(node, "Args")) {
      const name = value(child(arg, "Name"));
      const declared = child(arg, "Value");
      if (arg.Name === undefined) {
        if (
          declared !== undefined &&
          literalWord(declared) === undefined &&
          tainted(taintOfWord(reading, unit, declared, scope))
        )
          refuse(
            `${sourceOf(unit.text, arg)}: a declaration whose name this reader cannot read, of a tainted value`
          );
        const named = declared === undefined ? undefined : literalWord(declared);
        // A quoted `NAME=…` is an assignment to bash, read as a unit of its own (unitsOf).
        const assigned = declaredAssignment.exec(named ?? "")?.[1] ?? named;
        const key =
          assigned === undefined || !/^[A-Za-z_]\w*$/.test(assigned)
            ? undefined
            : keyOf(reading, assigned, scope);
        if ((nameref || maybeNameref) && key !== undefined) unknownTarget(key);
      } else if (maybeNameref && !nameref) {
        unknownTarget(keyOf(reading, name, scope));
        assign(arg);
      } else if (nameref) {
        const literal = declared === undefined ? undefined : literalWord(declared);
        const target = literal === undefined ? undefined : validTarget.exec(literal)?.[1];
        const key = keyOf(reading, name, scope);
        const reaches = target === undefined ? undefined : keyOf(reading, target, scope);
        // Two namerefs of one name with different targets make its target unknown.
        const known = reading.aliases.has(key) ? reading.aliases.get(key) : reaches;
        const now = known === reaches ? reaches : undefined;
        if (!reading.aliases.has(key) || reading.aliases.get(key) !== now) {
          reading.aliases.set(key, now);
          changed = true;
        }
      } else assign(arg);
    }
  }
  if (node.Type === "WordIter" && child(node, "Name") !== undefined) {
    const taint = clean();
    for (const item of nodes(node, "Items")) absorb(taint, taintOfWord(reading, unit, item, scope));
    write(value(child(node, "Name")), taint);
  }
  if (node.Type === "ParamExp" && !node.Excl) {
    const exp = child(node, "Exp");
    const assigned = child(exp, "Word");
    if ((exp?.Op === ":=" || exp?.Op === "=") && assigned !== undefined)
      write(value(child(node, "Param")), taintOfWord(reading, unit, assigned, scope));
  }
  if (node.Type === "CoprocClause" && child(child(node, "Stmt"), "Cmd")?.Type === "CallExpr")
    refuse(
      `${sourceOf(unit.text, node)}: a coproc of a simple command, whose settings shfmt reads as assignments, which this reader does not read`
    );
  if (!("Cmd" in node)) return changed;
  const command = child(node, "Cmd");
  if (command?.Type !== "CallExpr") return changed;
  const args = nodes(command, "Args");
  const first = commandAt(args.map(literalWord));
  if (first === undefined) return changed;
  const name = literalWord(args[first]);
  const rest = args.slice(first + 1);
  const into = (targets: readonly ShellNode[], taint: Taint, what: string): void => {
    for (const target of targets) {
      const literal = literalWord(target);
      const named = literal === undefined ? null : validTarget.exec(literal);
      if (named) write(named[1] ?? "", taint);
      else if (tainted(taint))
        refuse(
          `${what} ${sourceOf(unit.text, target)}: a write whose target name this reader cannot read, of a tainted value`
        );
    }
  };
  const lead = rest[0] === undefined ? "" : leadingText(rest[0]);
  if (name === "printf" && lead.startsWith("-v")) {
    // `-v` glued to a word the reader cannot read names a target it cannot read either.
    const option = literalWord(rest[0]);
    const target =
      option === "-v"
        ? rest[1]
        : option === undefined
          ? rest[0]
          : { Parts: [{ Type: "Lit", Value: option.slice(2) }] };
    const taint = clean();
    for (const word of rest.slice(option === "-v" ? 2 : 1))
      absorb(taint, taintOfWord(reading, unit, word, scope));
    if (target !== undefined) into([target], taint, option === undefined ? "printf" : "printf -v");
  }
  if (name === "read" || name === "mapfile" || name === "readarray") {
    const fed = inputOf(reading, unit, node, scope, input);
    const operands =
      name === "read"
        ? builtinOperands(rest, "adinNptu", "ers", evaluatorWords, "a")
        : builtinOperands(rest, "dnOsuCc", "t", evaluatorWords);
    if (operands === undefined) {
      if (tainted(fed))
        refuse(
          `${sourceOf(unit.text, command)}: a write whose target name this reader cannot read, of a tainted value`
        );
    } else {
      const targets = name === "read" ? operands.targets : operands.targets.slice(0, 1);
      const fallback = name === "read" ? "REPLY" : "MAPFILE";
      if (targets.length === 0) write(fallback, fed);
      into(targets, fed, name);
    }
  }
  if (name === "setting_flags" && first === 0 && citedChannel(reading, name)) {
    const taint = clean();
    for (const word of rest) absorb(taint, taintOfWord(reading, unit, word, scope));
    write("setting_flags", taint, pairsShape);
  }
  if (name === "set" && rest.length > 0 && !(literalWord(rest[0]) ?? "-").match(/^[-+][^-]/)) {
    const taint = clean();
    for (const word of rest)
      if (literalWord(word) !== "--") absorb(taint, taintOfWord(reading, unit, word, scope));
    write(scope, taint);
  }
  if (name !== undefined && first === 0 && reading.functions.has(name)) {
    const channel = channelOf(
      args,
      args.map(literalWord),
      (array) => shapeOf(reading, array, scope),
      (each) => citedChannel(reading, each)
    );
    // Each argument is written as one of all the call's arguments (`$@`), and under its position
    // (positionsRead): `#N` where the words before it each make one word, else `#*`.
    const taint = clean();
    let placed = true;
    rest.forEach((word, index) => {
      if (!oneWord(word)) placed = false;
      if (channel.has(index + 1)) return;
      // A function may reorder its arguments, so a shell beside `-c` still marks a possible
      // unread program even though programsOf reads the text where it stands in this call.
      const own = taintOfWord(reading, unit, word, scope);
      absorb(taint, own);
      write(`function ${name}#${placed ? index + 1 : "*"}`, own);
    });
    write(`function ${name}`, taint);
    write(`stdin function ${name}`, inputOf(reading, unit, node, scope, input));
  }
  return changed;
}

/** The text a statement hands the shell to parse: each `string` program of a simple command
 *  (programsOf), and each quoted `NAME=…` of a declaration (declaredAssignment). */
function stringsOf(
  node: ShellNode
): { command: string; text: ShellNode; args: readonly ShellNode[]; own: boolean }[] {
  if (node.Type === "CallExpr")
    return programsOf(nodes(node, "Args")).flatMap((program) =>
      program.kind === "string" ? [program] : []
    );
  if (node.Type !== "DeclClause") return [];
  return nodes(node, "Args").flatMap((arg) => {
    const word = child(arg, "Value");
    return arg.Name === undefined &&
      word !== undefined &&
      declaredAssignment.test(literalWord(word) ?? "")
      ? [{ command: value(child(node, "Variant")), text: word, args: [], own: false }]
      : [];
  });
}

/** The syntax tree of a string's literal text, or why there is none: it holds an expansion, so
 *  its text is known only at run time, or it does not parse. */
function parsedString(unit: Unit, text: ShellNode): ShellNode | string {
  const literal = literalWord(text);
  if (literal === undefined)
    return "a command string that is not literal text, which this reader does not read";
  const parsed = parseShellText(
    `start-settings-string:${unit.file}:${String(child(text, "Pos")?.Offset)}:${literal}`,
    literal
  );
  return "error" in parsed
    ? "a command string that does not parse as shell, which this reader does not read"
    : parsed.tree;
}

/** The units of a scan: each file, and each literal string of a unit that parses as shell
 *  (stringsOf). A string the reader cannot parse is refused where it is read (readCommand). */
function unitsOf(files: readonly { file: string; text: string; tree: ShellNode }[]): Unit[] {
  const units: Unit[] = files.map(({ file, text, tree }) => ({
    file,
    text: Buffer.from(text),
    tree,
    line: 0,
    scope: `script ${file}`,
  }));
  for (let index = 0; index < units.length; index++) {
    const unit = units[index] as Unit;
    commandsOf(unit, (node, scope) => {
      for (const string of stringsOf(node)) {
        const tree = parsedString(unit, string.text);
        if (typeof tree === "string") continue;
        const line = unit.line + lineOf(string.text) - 1;
        units.push({
          file: unit.file,
          text: Buffer.from(literalWord(string.text) ?? ""),
          tree,
          line,
          scope: string.own ? `string ${unit.file}:${line}` : scope,
          owner: scope,
        });
      }
    });
  }
  return units;
}

/** A one-word command with fixed literal pieces can name only functions containing those pieces
 * in order. Undefined means it has no fixed piece or can split into more than one word. Only the
 * word's own text counts: a variable's value is never read here, since a variable's writes
 * (`read`, `printf -v`, `for`, a nameref, `${x:=}`, an inherited value where no assignment runs
 * first) are not all seen, so a bare `"$fn"` stays unbounded. */
function fixedHeadCandidates(word: ShellNode, names: readonly string[]): string[] | undefined {
  if (!oneWord(word)) return undefined;
  const pieces: string[] = [];
  let literal = "";
  for (const token of tokens(word)) {
    if ("char" in token) literal += token.char;
    else {
      if (literal !== "") pieces.push(literal);
      literal = "";
    }
  }
  if (literal !== "") pieces.push(literal);
  if (pieces.length === 0) return undefined;
  return names.filter((name) => {
    let at = 0;
    for (const piece of pieces) {
      const found = name.indexOf(piece, at);
      if (found < 0) return false;
      at = found + piece.length;
    }
    return true;
  });
}

/** A literal trap action is harmless to `name` if it runs only on EXIT, terminates, or assigns
 * a different ordinary scalar. Unknown or returning handlers can change a caller's local. */
function trapsLeaveLocal(
  units: readonly Unit[],
  reading: Reading,
  name: string,
  scope?: string
): boolean {
  if (reading.functions.has("trap")) return false;
  let safe = true;
  const assigned = new Set<string>();
  for (const unit of units)
    commandsOf(unit, (node) => {
      if (node.Type !== "CallExpr") return;
      const args = nodes(node, "Args").map(literalWord);
      if (args[0] !== "trap" || args.length === 1 || args[1] === "-") return;
      if (args.length > 2 && args.slice(2).every((signal) => signal === "EXIT" || signal === "0"))
        return;
      const handler = args[1];
      if (
        handler !== undefined &&
        /^exit [1-9][0-9]*$/.test(handler) &&
        !reading.functions.has("exit")
      )
        return;
      const simple = handler === undefined ? null : /^([A-Za-z_]\w*)=[A-Za-z0-9_]+$/.exec(handler);
      if (simple?.[1] !== undefined && simple[1] !== name) assigned.add(simple[1]);
      else safe = false;
    });
  if (!safe) return false;
  // A handler's apparently unrelated assignment can reach a caller's local through a nameref.
  // If a nameref's target is one of the assigned names, writing the nameref changes the target.
  // If a nameref's target is the array name itself, any handler's assignment to that nameref
  // changes the array. Both require a literal target; a dynamic target is unknown.
  for (const unit of units)
    commandsOf(unit, (node, currentScope) => {
      if (node.Type !== "DeclClause") return;
      // A nameref in another function's local scope can't see a local in this function's scope,
      // because bash's local creates a new variable in that function's frame. Only a nameref in
      // the same scope, or at the top level (which the array's function inherits), can reach it.
      if (scope !== undefined && currentScope.startsWith("function ") && currentScope !== scope)
        return;
      const args = nodes(node, "Args");
      const isNameref = args.some(
        (arg) =>
          arg.Name === undefined && /^-[A-Za-z]*n/.test(literalWord(child(arg, "Value")) ?? "")
      );
      if (!isNameref) return;
      for (const arg of args) {
        if (arg.Name === undefined) continue;
        const refTarget = literalWord(child(arg, "Value"));
        if (refTarget === undefined) {
          safe = false;
        } else if (refTarget === name) {
          const refName = value(child(arg, "Name"));
          if (assigned.has(refName)) safe = false;
        } else if (assigned.has(refTarget)) {
          if (value(child(arg, "Name")) === name) safe = false;
        }
      }
    });
  return safe;
}

/** Literal first element of an ordinary local array, only while no parent-shell effect can
 * change it. Unknown calls, writes, aliases and returning traps invalidate the proof. */
function localArrayCommand(
  units: readonly Unit[],
  reading: Reading,
  unit: Unit,
  scope: string,
  word: ShellNode
): string | undefined {
  const name = wholeSplice(word);
  if (
    name === undefined ||
    unit.owner !== undefined ||
    !scope.startsWith("function ") ||
    !reading.locals.get(scope)?.has(name)
  )
    return undefined;
  const defs = reading.functionNodes.get(scope.slice("function ".length)) ?? [];
  if (defs.length !== 1) return undefined;
  const use = child(word, "Pos")?.Offset as number | undefined;
  if (use === undefined) return undefined;
  const statements = nodes(child(child(defs[0], "Body"), "Cmd"), "Stmts");
  const declarations = statements.flatMap((statement) => {
    const command = child(statement, "Cmd");
    const end = child(statement, "End")?.Offset as number | undefined;
    if (
      end === undefined ||
      end >= use ||
      command?.Type !== "DeclClause" ||
      value(child(command, "Variant")) !== "local"
    )
      return [];
    const args = nodes(command, "Args");
    if (
      args.length !== 2 ||
      literalWord(child(args[0], "Value")) !== "-a" ||
      value(child(args[1], "Name")) !== name
    )
      return [];
    return [{ end, array: child(args[1], "Array") }];
  });
  if (declarations.length !== 1 || declarations[0]?.array === undefined) return undefined;
  const { end, array } = declarations[0];
  const elements = nodes(array, "Elems");
  if (elements.length === 0 || elements.some((element) => child(element, "Index") !== undefined))
    return undefined;
  const first = child(elements[0], "Value");
  const head = literalWord(first);
  if (first === undefined || head === undefined || head === "" || !oneWord(first)) return undefined;
  const firstToken = tokens(first)[0];
  if (
    head.startsWith("~") &&
    firstToken !== undefined &&
    "char" in firstToken &&
    !firstToken.quoted
  )
    return undefined;
  const changesParent = (value: unknown): boolean => {
    if (Array.isArray(value)) return value.some(changesParent);
    if (typeof value !== "object" || value === null) return false;
    const node = value as ShellNode;
    if (node.Type === "CmdSubst") return Boolean(node.TempFile || node.ReplyVar);
    if (["ArithmExp", "ArithmCmd", "ProcSubst", "LetClause"].includes(String(node.Type)))
      return true;
    if (
      node.Type === "ParamExp" &&
      (node.Excl || node.Index || ["=", ":=", "@"].includes(String(child(node, "Exp")?.Op)))
    )
      return true;
    return Object.values(node).some(changesParent);
  };
  if (elements.some((element) => changesParent(child(element, "Value")))) return undefined;
  if (!trapsLeaveLocal(units, reading, name, scope)) return undefined;
  let safe = true;
  commandsOf(unit, (node, currentScope) => {
    if (!safe || currentScope !== scope) return;
    const offset = child(node, "Pos")?.Offset as number | undefined;
    if (offset === undefined || offset < end || offset >= use) return;
    if (
      ["ArithmExp", "ArithmCmd", "ProcSubst", "LetClause", "DeclClause"].includes(String(node.Type))
    ) {
      safe = false;
      return;
    }
    if (node.Type === "ParamExp") {
      const plainArray =
        value(child(node, "Param")) === name &&
        !node.Excl &&
        literalWord(child(node, "Index")) === "@" &&
        !node.Exp &&
        !node.Slice &&
        !node.Repl;
      if (
        !plainArray &&
        (node.Excl || node.Index || ["=", ":=", "@"].includes(String(child(node, "Exp")?.Op)))
      )
        safe = false;
      if (!safe) return;
    }
    if (node.Type !== "CallExpr") return;
    const args = nodes(node, "Args");
    if (nodes(node, "Assigns").length !== 0) {
      safe = false;
      return;
    }
    const command = literalWord(args[0]);
    if (
      command === undefined &&
      args[0] !== undefined &&
      wholeSplice(args[0]) === name &&
      !reading.functions.has(head)
    )
      return;
    if (
      command === undefined ||
      reading.functions.has(command) ||
      ![":", "true", "false", "test", "[", "printf"].includes(command)
    ) {
      safe = false;
      return;
    }
    if (
      command === "printf" &&
      (args[1] === undefined ||
        literalWord(args[1]) === undefined ||
        (literalWord(args[1]) ?? "").startsWith("-v"))
    )
      safe = false;
  });
  return safe ? head : undefined;
}

/** `enable` can disable or replace the builtins a control-flow proof relies on. */
function builtinsMayChange(units: readonly Unit[]): boolean {
  let found = false;
  for (const unit of units)
    commandsOf(unit, (node) => {
      if (node.Type !== "CallExpr") return;
      const args = nodes(node, "Args").map(literalWord);
      const at = commandAt(args);
      if (at !== undefined && args[at] === "enable") found = true;
    });
  return found;
}

/** A basename inequality followed by an unconditional break leaves only the equal basename at
 * the next statement in the same loop. Unknown traps or effects keep the command unknown. */
function guardedBasename(
  units: readonly Unit[],
  reading: Reading,
  unit: Unit,
  scope: string,
  word: ShellNode
): string | undefined {
  if (
    unit.owner !== undefined ||
    !scope.startsWith("function ") ||
    reading.functions.has("[") ||
    reading.functions.has("break")
  )
    return undefined;
  const parts = tokens(word);
  const token = parts[0];
  if (!oneWord(word) || parts.length !== 1 || token === undefined || !("expansion" in token))
    return undefined;
  const part = token.expansion;
  const name = value(child(part, "Param"));
  if (
    part.Type !== "ParamExp" ||
    part.Excl ||
    part.Index ||
    part.Exp ||
    part.Slice ||
    part.Repl ||
    part.Length ||
    part.Names ||
    !reading.locals.get(scope)?.has(name)
  )
    return undefined;
  const defs = reading.functionNodes.get(scope.slice("function ".length)) ?? [];
  const use = child(word, "Pos")?.Offset as number | undefined;
  if (defs.length !== 1 || use === undefined || !trapsLeaveLocal(units, reading, name))
    return undefined;
  const contains = (candidate: unknown): boolean => {
    if (typeof candidate !== "object" || candidate === null || Array.isArray(candidate))
      return false;
    const node = candidate as ShellNode;
    const begin = child(node, "Pos")?.Offset as number | undefined;
    const end = child(node, "End")?.Offset as number | undefined;
    return begin !== undefined && end !== undefined && begin <= use && use < end;
  };
  const guards: { guard: ShellNode; statement: ShellNode; positive: boolean }[] = [];
  const visit = (value: unknown, inLoop: boolean): void => {
    if (Array.isArray(value)) {
      const at = value.findIndex(contains);
      if (at < 0) return;
      const statement = value[at] as ShellNode;
      const previous = at > 0 ? child(value[at - 1] as ShellNode, "Cmd") : undefined;
      if (inLoop && previous?.Type === "IfClause")
        guards.push({ guard: previous, statement, positive: false });
      visit(statement, inLoop);
      return;
    }
    if (typeof value !== "object" || value === null || !contains(value)) return;
    const node = value as ShellNode;
    if (node.Type === "IfClause") {
      const then = nodes(node, "Then");
      if (then.length > 0 && contains(then[0]))
        guards.push({ guard: node, statement: then[0] as ShellNode, positive: true });
    }
    const loop = inLoop || ["WhileClause", "ForClause", "CStyleLoop"].includes(String(node.Type));
    for (const next of Object.values(node)) visit(next, loop);
  };
  visit(child(defs[0], "Body"), false);
  for (const { guard, statement, positive } of guards) {
    if ((!positive && child(guard, "Else") !== undefined) || nodes(guard, "Cond").length !== 1)
      continue;
    const condition = child(nodes(guard, "Cond")[0], "Cmd");
    const args = nodes(condition, "Args");
    if (
      condition?.Type !== "CallExpr" ||
      args.length !== 5 ||
      literalWord(args[0]) !== "[" ||
      literalWord(args[2]) !== (positive ? "=" : "!=") ||
      literalWord(args[4]) !== "]"
    )
      continue;
    const base = literalWord(args[3]);
    if (
      base === undefined ||
      base === "" ||
      base.includes("/") ||
      args[1] === undefined ||
      !oneWord(args[1])
    )
      continue;
    const testParts = tokens(args[1]);
    const testToken = testParts[0];
    if (testParts.length !== 1 || testToken === undefined || !("expansion" in testToken)) continue;
    const tested = testToken.expansion;
    if (
      tested.Type !== "ParamExp" ||
      value(child(tested, "Param")) !== name ||
      tested.Excl ||
      tested.Index ||
      child(tested, "Exp")?.Op !== "##" ||
      literalWord(child(child(tested, "Exp"), "Word")) !== "*/"
    )
      continue;
    if (!positive) {
      const then = nodes(guard, "Then");
      const last = child(then[then.length - 1], "Cmd");
      const lastArgs = nodes(last, "Args").map(literalWord);
      if (last?.Type !== "CallExpr" || lastArgs.length !== 1 || lastArgs[0] !== "break") continue;
      // Before the break allow only assignments: a call or nested control could change what runs.
      if (
        then.slice(0, -1).some((step) => {
          const command = child(step, "Cmd");
          return command?.Type !== "CallExpr" || nodes(command, "Args").length !== 0;
        })
      )
        continue;
    }
    let safe = true;
    const start = child(statement, "Pos")?.Offset as number | undefined;
    if (start === undefined) continue;
    commandsOf(unit, (node, currentScope) => {
      if (!safe || currentScope !== scope) return;
      const offset = child(node, "Pos")?.Offset as number | undefined;
      if (offset === undefined || offset < start || offset >= use) return;
      if (
        ["ArithmExp", "ArithmCmd", "ProcSubst", "LetClause", "DeclClause"].includes(
          String(node.Type)
        )
      )
        safe = false;
      if (node.Type === "ParamExp" && ["=", ":="].includes(String(child(node, "Exp")?.Op)))
        safe = false;
      if (node.Type === "CallExpr" && nodes(node, "Args").length > 0) safe = false;
    });
    if (safe && !builtinsMayChange(units)) return base;
  }
  return undefined;
}

/** Function bodies that may run in this source context. An unresolved command activates every
 * function, not none; an orphan library has an unknown caller and starts with every body active. */
function reachableScopes(units: readonly Unit[], reading: Reading, orphan: boolean): Set<string> {
  const edges = new Map<string, Set<string>>();
  const wildcard = new Set<string>();
  const add = (from: string, to: string): void => {
    const targets = edges.get(from) ?? new Set<string>();
    targets.add(to);
    edges.set(from, targets);
  };
  const functionNames = [...reading.functions.keys()];
  const roots = new Set<string>();
  for (const unit of units) {
    if (unit.owner === undefined) roots.add(unit.scope);
    else add(unit.owner, unit.scope);
    commandsOf(unit, (node, scope) => {
      if (node.Type !== "CallExpr") return;
      const args = nodes(node, "Args");
      for (const word of args) {
        const name = literalWord(word);
        if (name !== undefined && reading.functions.has(name)) add(scope, `function ${name}`);
      }
      for (const program of programsOf(args))
        if (program.kind === "string" && literalWord(program.text) === undefined)
          wildcard.add(scope);
      const command = commandAt(args.map(literalWord));
      if (command !== undefined && literalWord(args[command]) === "eval") wildcard.add(scope);
      if (command !== undefined && command > 0) {
        const word = args[command];
        if (word !== undefined && literalWord(word) === undefined) wildcard.add(scope);
      }
      const first = args[0];
      if (first === undefined || literalWord(first) !== undefined) return;
      const fixed = fixedHeadCandidates(first, functionNames);
      if (fixed !== undefined) {
        const evaluators = fixedHeadCandidates(first, evaluatorNames);
        if (evaluators !== undefined && evaluators.length > 0) wildcard.add(scope);
        for (const name of fixed) add(scope, `function ${name}`);
        return;
      }
      const arrayHead = localArrayCommand(units, reading, unit, scope, first);
      if (arrayHead !== undefined) {
        if (reading.functions.has(arrayHead)) add(scope, `function ${arrayHead}`);
        if (runsText(arrayHead) || ["command", "builtin", ".", "source"].includes(arrayHead))
          wildcard.add(scope);
        return;
      }
      const basename = guardedBasename(units, reading, unit, scope, first);
      if (basename !== undefined) {
        if (runsText(basename) || ["command", "builtin", ".", "source"].includes(basename))
          wildcard.add(scope);
        for (const name of functionNames)
          if (name.slice(name.lastIndexOf("/") + 1) === basename) add(scope, `function ${name}`);
        return;
      }
      const position = wholeArguments(first) ? 1 : positionalCommand(first);
      if (position !== undefined) {
        const forwarded = forwardedCalls(reading, scope, node);
        if (forwarded !== undefined) {
          const candidates = forwarded.calls.map((call) => call[forwarded.skip + position - 1]);
          if (
            candidates.every(
              (candidate) => candidate === undefined || literalWord(candidate) !== undefined
            )
          ) {
            for (const candidate of candidates) {
              const name = literalWord(candidate);
              if (name !== undefined && reading.functions.has(name)) add(scope, `function ${name}`);
              if (
                name !== undefined &&
                (runsText(name) || ["command", "builtin", ".", "source"].includes(name))
              )
                wildcard.add(scope);
            }
            return;
          }
        }
      }
      wildcard.add(scope);
    });
  }
  if (orphan) for (const name of functionNames) roots.add(`function ${name}`);
  const pending = [...roots];
  const reached = new Set(roots);
  while (pending.length > 0) {
    const from = pending.pop() as string;
    const next = [...(edges.get(from) ?? [])];
    if (wildcard.has(from)) next.push(...functionNames.map((name) => `function ${name}`));
    for (const to of next) {
      if (reached.has(to)) continue;
      reached.add(to);
      pending.push(to);
    }
  }
  return reached;
}

function activeScope(reading: Reading, unit: Unit, scope: string): boolean {
  return (
    reading.reachable.has(scope) && (unit.owner === undefined || reading.reachable.has(unit.owner))
  );
}

/** The value domain is the product of four finite powersets (setting names, cased names, tails,
 *  unread source words), an evaluator bit, a shape mask and a flat nameref target. Join unions
 *  the sets and evaluator bit, intersects shape proofs, and widens conflicting nameref targets
 *  to unknown. No concrete command value is tracked: an unknown head reaches every function.
 *  Each variable and function argument has one joined value per script. The domain's atoms come
 *  from that script's finite syntax, so iteration needs no lossy set-size cutoff. */
function readWrites(units: readonly Unit[], orphan: boolean): Reading {
  const reading: Reading = {
    variables: new Map(),
    aliases: new Map(),
    functions: new Map(),
    functionNodes: new Map(),
    callWords: new Map(),
    callScopes: new Map(),
    moves: new Map(),
    locals: new Map(),
    shapes: new Map(),
    calls: new Map(),
    moved: new Set(),
    mentioned: new Set(),
    refused: new Map(),
    reachable: new Set(),
    units,
  };
  for (const unit of units) {
    const commandWords = new Set<ShellNode>();
    commandsOf(unit, (node, scope) => {
      if (node.Type === "FuncDecl") {
        const name = value(child(node, "Name"));
        reading.functions.set(name, [...(reading.functions.get(name) ?? []), unit.file]);
        reading.functionNodes.set(name, [...(reading.functionNodes.get(name) ?? []), node]);
      }
      const call = "Cmd" in node ? child(node, "Cmd") : undefined;
      if (call?.Type === "CallExpr") {
        const args = nodes(call, "Args");
        const literals = args.map(literalWord);
        if (args[0] !== undefined) commandWords.add(args[0]);
        const command = literals[0];
        if (command !== undefined) {
          // Past a word that may make no word or many, no argument's position is known.
          let placed = true;
          const named = args.slice(1).map((word, at) => {
            const literal = placed ? literals[at + 1] : undefined;
            if (!oneWord(word)) placed = false;
            return literal !== undefined && /^[A-Za-z_]\w*$/.test(literal) ? literal : undefined;
          });
          reading.calls.set(command, [...(reading.calls.get(command) ?? []), named]);
          reading.callWords.set(command, [
            ...(reading.callWords.get(command) ?? []),
            args.slice(1),
          ]);
          reading.callScopes.set(command, [...(reading.callScopes.get(command) ?? []), scope]);
        }
        const first = commandAt(literals);
        const runs = first === undefined ? undefined : literals[first];
        // `set` moves the arguments with any word but an option (`-e`, `+x`) or `-o`'s name.
        const rest = first === undefined ? [] : literals.slice(first + 1);
        let sets = false;
        for (let at = 0; at < rest.length && !sets; at++) {
          const word = rest[at];
          if (word === undefined || word === "-" || word === "--" || !/^[-+]/.test(word))
            sets = true;
          else if (/^[-+]o$/.test(word)) at++;
        }
        if (scope.startsWith("function ") && (runs === "shift" || (runs === "set" && sets))) {
          reading.moved.add(scope);
          reading.moves.set(scope, (reading.moves.get(scope) ?? 0) + 1);
        }
      }
      const variant = value(child(node, "Variant"));
      if (node.Type !== "DeclClause" || !scope.startsWith("function ")) return;
      const args = nodes(node, "Args");
      const global = args.some(
        (arg) =>
          arg.Name === undefined && /^-[A-Za-z]*g/.test(literalWord(child(arg, "Value")) ?? "")
      );
      if (variant !== "local" && (global || (variant !== "declare" && variant !== "typeset")))
        return;
      const own = reading.locals.get(scope) ?? new Set<string>();
      for (const arg of args) {
        const name =
          arg.Name === undefined ? literalWord(child(arg, "Value")) : value(child(arg, "Name"));
        if (name !== undefined && /^[A-Za-z_]\w*$/.test(name)) own.add(name);
      }
      reading.locals.set(scope, own);
    });
    for (const word of wordsOf(unit.tree)) {
      const literal = commandWords.has(word) ? undefined : literalWord(word);
      if (literal !== undefined) reading.mentioned.add(literal);
    }
  }
  for (const unit of units) commandsOf(unit, (_node, scope) => reading.reachable.add(scope));
  reading.reachable = reachableScopes(units, reading, orphan);
  for (;;) {
    const next = reachableScopes(units, reading, orphan);
    let changed = false;
    for (const scope of next) {
      if (reading.reachable.has(scope)) continue;
      reading.reachable.add(scope);
      changed = true;
    }
    if (!changed) break;
  }
  for (let round = 0; ; round++) {
    if (round === 32) throw new Error("the start reader's writes did not settle in 32 rounds");
    let changed = false;
    for (const unit of units)
      commandsOf(unit, (node, scope, input) => {
        if (!activeScope(reading, unit, scope)) return;
        if (writes(reading, unit, node, scope, input)) changed = true;
        // A `-c` string's arguments are the words after its text.
        for (const string of stringsOf(node)) {
          if (!string.own) continue;
          const taint = clean();
          for (const word of string.args.slice(1))
            absorb(taint, taintOfWord(reading, unit, word, scope));
          const key = `string ${unit.file}:${unit.line + lineOf(string.text) - 1}`;
          if (absorb(taintOf(reading, key), taint)) changed = true;
        }
      });
    if (!changed) return reading;
  }
}

type CommandReading = { names: string[]; refused: string[] };

/** One simple command, read: each secret-named setting its words give a process's arguments,
 *  directly or through a variable (readWord), each word the reader cannot read, and each
 *  program it runs that the reader cannot read (programsOf), refused by name. */
function readCommand(reading: Reading, unit: Unit, call: ShellNode, scope: string): CommandReading {
  const names: string[] = [];
  const refused: string[] = [];
  const args = nodes(call, "Args");
  const literals = args.map(literalWord);
  const first = commandAt(literals);
  if (first === undefined) return { names, refused };
  if (args.length === 0 || passedOver(literals[first], literals[first + 1], first === 0))
    return { names, refused };
  const command = literals[first] ?? sourceOf(unit.text, args[first] as ShellNode);
  if (literals[first] === "eval") {
    refused.push(`${sourceOf(unit.text, call)}: eval runs text this reader does not read`);
    return { names, refused };
  }
  for (const program of programsOf(args)) {
    if (program.kind === "word") {
      // A command word built from the function's own arguments is known only from its callers
      // (argumentsResolved); where they are not all seen, its value is unread whatever they give.
      const unresolved =
        readsOwnArguments(program.word, scope) && !argumentsResolved(reading, scope);
      if (unresolved || taintOfWord(reading, unit, program.word, scope).runs)
        refused.push(
          `"${sourceOf(unit.text, program.word)}": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read`
        );
    } else if (program.kind === "xargs")
      refused.push("xargs: xargs makes its input into arguments, which this reader does not read");
    else if (program.kind === "stdin")
      refused.push(
        `${program.command}: a shell that reads its program from standard input, which this reader does not read`
      );
    else if (program.kind === "split")
      refused.push(
        `${program.command}: env splits its text into words, which this reader does not read`
      );
    else {
      const tree = parsedString(unit, program.text);
      if (typeof tree === "string")
        refused.push(`${program.command} ${sourceOf(unit.text, program.text)}: ${tree}`);
    }
  }
  const channel =
    first === 0
      ? channelOf(
          args,
          literals,
          (array) => shapeOf(reading, array, scope),
          (each) => citedChannel(reading, each)
        )
      : new Set<number>();
  args.forEach((word, at) => {
    if (at < first || channel.has(at)) return;
    const read = readWord(reading, unit, word, scope, false);
    for (const { name, through } of read.found)
      names.push(through === undefined ? name : `${name} (through ${through})`);
    for (const { text, why, whole, from } of read.unread)
      refused.push(
        whole
          ? `${command} ${text}: ${why}`
          : from === undefined
            ? `${text}: ${why}`
            : `${text}: ${why}, from ${from.join(" ")}`
      );
  });
  return { names: [...new Set(names)], refused: [...new Set(refused)] };
}

/** What the scan takes as given about the environment the scripts run in: LEGION_E2E_KIND names
 *  the kind binary to run (lib/kind-sandbox.sh), so `"$kind_bin" create cluster` is that program
 *  and not `source` of a file named create. */
const assumptions = { programs: ["LEGION_E2E_KIND"] } as const;

/** The source scan of `tree` (`./source-scan`), once per tree: every script of its scripts/e2e and
 *  scripts/e2e/lib, and every file a source in one of them reaches, wherever in the tree, read as
 *  the shell reads it. A start that leaks lives as readily in a sourced library as in the script,
 *  so the scan reads what the scripts reach and not only the scripts. The tree is the checkout
 *  unless a control names one of its own. */
const scans = new Map<string, SourceScan>();
function scanOf(tree: string): SourceScan {
  let found = scans.get(tree);
  if (found === undefined) {
    // The files that are there, not the tracked ones: a script added and not yet committed runs
    // like any other, so the scan reads it too. They are read in the order of their names, which
    // is the same on every machine, and not in the order the file system lists them.
    const scripts = [join(tree, "scripts", "e2e"), join(tree, "scripts", "e2e", "lib")]
      .flatMap((dir) =>
        readdirSync(dir)
          .sort()
          .map((name) => join(dir, name))
      )
      .filter((path) => path.endsWith(".sh"));
    found = scanSources(tree, scripts, assumptions);
    scans.set(tree, found);
  }
  return found;
}

/** Every file the scan read. */
export function scanned(tree: string = repoRoot): string[] {
  return scanOf(tree).read;
}

/** Every source command of a scanned file whose file the scan cannot name, with why, in the
 *  order of their text. Such a file is never read, so a start that leaks inside it is unseen: the
 *  scan refuses these rather than passing over them. */
export function unreadable(tree: string = repoRoot): string[] {
  return [...scanOf(tree).refused].sort();
}

/** The reading of every simple command of every scanned file, and of every command string one
 *  runs, at its file and line, with the writes the reader refuses; kept per tree. */
const commandReadings = new Map<string, { at: string; reading: CommandReading }[]>();
function scannedCommands(tree: string): { at: string; reading: CommandReading }[] {
  const known = commandReadings.get(tree);
  if (known !== undefined) return known;
  const found: { at: string; reading: CommandReading }[] = [];
  const files = new Map<string, { file: string; text: string; tree: ShellNode }>();
  for (const path of scanned(tree)) {
    const parsed = parseShellFile(path);
    if ("error" in parsed)
      found.push({ at: relative(tree, path), reading: { names: [], refused: [parsed.error] } });
    else files.set(path, { file: relative(tree, path), text: parsed.text, tree: parsed.tree });
  }
  for (const group of scanOf(tree).readByScript) {
    const units = unitsOf(
      group.read.flatMap((path) => {
        const file = files.get(path);
        return file === undefined ? [] : [file];
      })
    );
    const reading = readWrites(units, (statSync(group.script).mode & 0o111) === 0);
    for (const [at, refused] of reading.refused)
      found.push({ at, reading: { names: [], refused } });
    for (const unit of units)
      commandsOf(unit, (node, scope) => {
        if (!activeScope(reading, unit, scope)) return;
        if (node.Type !== "CallExpr") return;
        found.push({
          at: `${unit.file}:${unit.line + lineOf(node)}`,
          reading: readCommand(reading, unit, node, scope),
        });
      });
  }
  commandReadings.set(tree, found);
  return found;
}

/** Every command whose arguments carry a secret-named setting, as `file:line: NAMES`. */
export function startsWithSecretArguments(tree: string = repoRoot): string[] {
  const byLine = new Map<string, string[]>();
  for (const { at, reading } of scannedCommands(tree))
    if (reading.names.length > 0)
      byLine.set(at, [...new Set([...(byLine.get(at) ?? []), ...reading.names])]);
  return [...byLine].map(([at, names]) => `${at}: ${names.join(" ")}`);
}

/** Every word, write or program the reader refuses, by file and line. */
export function unreadableStarts(tree: string = repoRoot): string[] {
  return [
    ...new Set(
      scannedCommands(tree).flatMap(({ at, reading }) =>
        reading.refused.map((why) => `${at}: ${why}`)
      )
    ),
  ].sort();
}

/** Each finding the scan makes in a process's arguments, as `file:line: FINDING`, with the
 *  expansion that carries it (`NAME (through $x)`) where one does. */
export function secretSettingsFound(tree: string = repoRoot): string[] {
  const found = new Set<string>();
  for (const { at, reading } of scannedCommands(tree))
    for (const name of reading.names) found.add(`${at}: ${name}`);
  return [...found];
}
