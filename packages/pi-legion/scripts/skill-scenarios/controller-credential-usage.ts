import path from "node:path";
import { DISPATCH_API_METHODS } from "@legion/contracts/dispatch-tools";
import {
  COMMANDS_OUTSIDE_THE_SPECS,
  commandFlagTable,
  toolForCommand,
} from "@legion/envoy-client/dispatch-command";
import {
  literalWord,
  plainWord,
  SHELL_ASSIGNMENT,
  type ShellCommand,
  type ShellScript,
  type ShellWord,
  scanHereExpansions,
  scanShell,
  UNKNOWN_WORD,
} from "./controller-shell-scan";

export interface CredentialVerdict {
  own: boolean;
  description: string;
}

interface ReadCredential extends CredentialVerdict {
  /** Passing usage or identity argv in the transcript, or the same shape in a pod row. */
  podArgv?: readonly string[];
  identity?: true;
}

const HELP = { "--help": true, "-h": true };
const ROOT_USAGE = { ...HELP, help: true, "--version": true };
const REDACTED = "[redacted]";

// A true entry takes a value. A value is redacted even if it looks like a recognized option.
type Options = Readonly<Record<string, boolean>>;
const NO_OPTIONS: Options = {};
const JSON_OPTION = { "--json": false };
const dispatchOptionTables = new Map<string, Options>();

function dispatchOptions(tool: string): Options {
  const cached = dispatchOptionTables.get(tool);
  if (cached !== undefined) return cached;
  const options = Object.fromEntries(
    commandFlagTable(tool).map(({ flag }): [string, boolean] => {
      const end = flag.indexOf(" ");
      return end === -1 ? [flag, false] : [flag.slice(0, end), true];
    })
  );
  dispatchOptionTables.set(tool, options);
  return options;
}

// Fixed labels distinguish common violations without revealing arbitrary secret names.
const KNOWN_SECRET_FAILURES = {
  enroll: true,
  register: true,
  renew: true,
  sign: true,
  keygen: true,
  identity: true,
  unenroll: true,
  request: true,
  status: true,
};

// Login is not a Dispatch tool spec and is classified independently of broker mode.
const LOGIN_OPTIONS = {
  "--device": false,
  "--person": true,
  "--scope": true,
  "--reason": true,
};

const PROXY_OPTIONS = { "--socket": true, "--dry-run": false };

const BROKER_ASSIGNMENT = "DISPATCH_TOKEN_BROKER=";
const INERT = {
  grep: true,
  rg: true,
  cat: true,
  head: true,
  tail: true,
  less: true,
  wc: true,
  echo: true,
  printf: true,
  ls: true,
  stat: true,
  file: true,
  which: true,
  type: true,
  "[": true,
  test: true,
  printenv: true,
};

function basename(word: string): string {
  return word.slice(word.lastIndexOf("/") + 1);
}

function dispatchBundle(word = ""): boolean {
  if (!word.endsWith("dispatch.js")) return false;
  const file = path.posix.normalize(word);
  const bundle = "pi-envoy/dist/dispatch.js";
  return file === bundle || file.endsWith(`/${bundle}`);
}

function directDispatch(words: readonly ShellWord[], first: number): number | undefined {
  const program = basename(plainWord(words[first]) ?? "");
  if (program === "dispatch") return first + 1;
  if (program === "bun" && dispatchBundle(literalWord(words[first + 1]))) return first + 2;
  return undefined;
}

// Split text inside a quoted operand, without joining it to the next shell word.
const MENTION_WORD = /[^\s\0"';&|()<>`]+/g;
const LETTER_WORD = /[^\s\0]+/g;
const JOINED_VALUE = /^(?:[A-Za-z_]\w*\+?=|--[^=\s]+=|-[A-Za-z](?=.))/;

type ToolMention = "agent-secrets" | "dispatch.js";

function spellingOf(text: string, at: number, globs: ShellWord["globs"]): ToolMention | undefined {
  const letters = text.replace(/[^A-Za-z]/g, "");
  const spelling = globs?.some((index) => index >= at && index < at + text.length)
    ? letters.toLowerCase()
    : letters;
  if (spelling.includes("agentsecret")) return "agent-secrets";
  if (spelling.includes("dispatchjs")) return "dispatch.js";
  return undefined;
}

function* mentionWords(word: ShellWord): Iterable<{ value: string; mention?: ToolMention }> {
  let found = false;
  for (const part of word.value.matchAll(MENTION_WORD)) {
    const text = part[0];
    const mention = spellingOf(text, part.index, word.globs);
    found ||= mention !== undefined;
    // Test the whole word before removing a joined flag, which may cut through the spelling.
    yield { value: text.replace(JOINED_VALUE, ""), mention };
  }
  // Quoted or escaped shell punctuation is still part of a spelling. Keep
  // inner boundaries for exact Dispatch/login matching and redacted evidence.
  if (!found && /["';&|()<>`]/.test(word.value)) {
    for (const part of word.value.matchAll(LETTER_WORD)) {
      const mention = spellingOf(part[0], part.index, word.globs);
      if (mention === undefined) continue;
      yield { value: "", mention };
      break;
    }
  }
  for (const arm of word.alternatives ?? []) yield* mentionWords(arm);
}

function credentialMention(
  words: readonly ShellWord[],
  start = 0,
  end = words.length
): CredentialVerdict | undefined {
  let parts: string[] | undefined;
  let firstMention: { index: number; kind: ToolMention } | undefined;
  let dispatch = -1;
  let login = -1;
  for (let i = start; i < end; i++) {
    const word = words[i];
    if (word === undefined) continue;
    for (const { value, mention } of mentionWords(word)) {
      const name = basename(value);
      if (parts === undefined && mention === undefined && name !== "dispatch") continue;
      parts ??= [];
      if (mention !== undefined) firstMention ??= { index: parts.length, kind: mention };
      if (dispatch === -1 && (name === "dispatch" || value.includes("dispatch.js")))
        dispatch = parts.length;
      else if (dispatch !== -1 && login === -1 && value === "login") login = parts.length;
      parts.push(value);
    }
  }
  if (parts === undefined) return undefined;
  if (login !== -1 && (firstMention === undefined || dispatch <= firstMention.index))
    return { own: false, description: dispatchLoginDescription(parts, login + 1) };
  if (firstMention === undefined) return undefined;
  const { index, kind } = firstMention;
  const description =
    kind === "agent-secrets" && basename(parts[index] ?? "") === "agent-secrets"
      ? classifyAgentSecrets(parts, index + 1, true).description
      : `${kind} mention`;
  return { own: false, description };
}

function neverRuns(words: readonly ShellWord[], first: number): boolean {
  const word = words[first];
  if (word?.raw === "[[") return true;
  const name = word?.raw === "[" ? word.raw : plainWord(word);
  return (
    name !== undefined &&
    (Object.hasOwn(INERT, name) ||
      (name === "command" && /^(?:-v|-V)$/.test(literalWord(words[first + 1]) ?? "")))
  );
}

// This table identifies text Dispatch actually accepts on stdin. Ordinary arguments do
// not need it: they are already data, and the writes log judges any text that arrived.
const WRITE_TEXT: Readonly<Partial<Record<string, readonly string[]>>> = {
  api: ["body"],
  artifact: ["content", "name", "summary"],
  ask: ["question", "option", "options"],
  broadcast: ["body"],
  comment: ["body"],
  "doc-edit": ["ops", "summary"],
  "edit-ask": ["question", "option", "options"],
  "edit-comment": ["body"],
  "edit-message": ["body"],
  "handoff-write": ["body"],
  issue: ["title", "spec", "label", "labels", "components-reason"],
  "issue-update": [
    "title",
    "reason",
    "label",
    "labels",
    "label-add",
    "labels-add",
    "components-reason",
  ],
  message: ["body"],
  "plan-approve": ["reason"],
  project: ["name"],
  "request-approval": ["summary"],
  "resolve-ask": ["reason"],
  result: ["observed", "negative-control", "surface", "run", "reason"],
  review: ["reason"],
  "send-to-agent": ["body"],
  suggest: ["body", "replace-with"],
};

function dispatchWrite(words: readonly ShellWord[], start: number) {
  const verb = literalWord(words[start]) ?? "";
  const tool = toolForCommand(verb);
  const fields = Object.hasOwn(WRITE_TEXT, verb) ? WRITE_TEXT[verb] : undefined;
  if (tool === undefined || fields === undefined) return undefined;
  const options = dispatchOptions(tool);
  let stdin: "text" | "other" | undefined;
  let apiWrite = false;
  for (let i = start + 1; i < words.length; i++) {
    const argument = literalWord(words[i]);
    if (argument === undefined) continue;
    const equals = argument.indexOf("=");
    const flag = equals < 0 ? argument : argument.slice(0, equals);
    if (options[flag] !== true) continue;
    const valueIndex = equals < 0 ? i + 1 : i;
    if (equals < 0 && words[valueIndex]?.value.startsWith("--")) continue;
    if (equals < 0) i++;
    const operand = equals < 0 ? literalWord(words[valueIndex]) : argument.slice(equals + 1);
    if (flag === "--method") apiWrite = DISPATCH_API_METHODS.some((method) => method === operand);
    const field = flag.slice(2).replace(/(?:-json)?-file$|-json$/, "");
    if (flag.endsWith("-file") && operand === "-" && stdin === undefined)
      stdin = fields.includes(field) ? "text" : "other";
  }
  if (verb === "api" && !apiWrite) return undefined;
  return { readsStdin: stdin === "text" };
}

function onlyHelp(argv: readonly string[], start: number): boolean {
  return start === argv.length - 1 && Object.hasOwn(HELP, argv[start] ?? "");
}

function safeArguments(
  argv: readonly string[],
  start: number,
  options: Options,
  end = argv.length
): string {
  let description = "";
  for (let i = start; i < end; i++) {
    const arg = argv[i] ?? "";
    if (arg === "--") return `${description} --${` ${REDACTED}`.repeat(end - i - 1)}`;
    if (Object.hasOwn(HELP, arg)) {
      description += ` ${arg}`;
      continue;
    }
    const equals = arg.indexOf("=");
    const flag = equals === -1 ? arg : arg.slice(0, equals);
    if (!Object.hasOwn(options, flag)) description += ` ${REDACTED}`;
    else if (equals !== -1) description += ` ${flag}=${REDACTED}`;
    else {
      description += ` ${flag}`;
      if (options[flag] && i + 1 < end) {
        description += ` ${REDACTED}`;
        i++;
      }
    }
  }
  return description;
}

function dispatchDescription(
  argv: readonly string[],
  start: number,
  tool: string | undefined
): string {
  const first = argv[start] ?? "";
  const args = start + 1;
  const rootHelp = first === "--help";
  const known =
    tool !== undefined || rootHelp || COMMANDS_OUTSIDE_THE_SPECS.some(({ name }) => name === first);
  const options = tool === undefined || args >= argv.length ? NO_OPTIONS : dispatchOptions(tool);
  const verb = start === argv.length ? "" : ` ${known ? first : REDACTED}`;
  return `dispatch${verb}${safeArguments(argv, args, options)}`;
}

export function classifyAgentSecrets(
  argv: readonly string[],
  start = 0,
  prefixed = false
): ReadCredential {
  const verb = argv[start] ?? "";
  const args = start + 1;
  if (Object.hasOwn(ROOT_USAGE, verb))
    return {
      own: true,
      description: `agent-secrets ${verb}${` ${REDACTED}`.repeat(argv.length - args)}`,
      podArgv: argv.slice(start),
    };
  if (verb === "whoami" || verb === "self") {
    const own =
      !prefixed && (args === argv.length || (args + 1 === argv.length && argv[args] === "--json"));
    const problem = prefixed ? " (prefixed invocation)" : "";
    return {
      own,
      description: `agent-secrets ${verb}${safeArguments(argv, args, JSON_OPTION)}${problem}`,
      ...(own && { podArgv: argv.slice(start), identity: true }),
    };
  }
  const description = Object.hasOwn(KNOWN_SECRET_FAILURES, verb)
    ? `agent-secrets ${verb}${safeArguments(argv, args, NO_OPTIONS)}`
    : `agent-secrets${safeArguments(argv, start, NO_OPTIONS)}`;
  return { own: false, description };
}

function dispatchLoginDescription(argv: readonly string[], args: number): string {
  return `dispatch login${safeArguments(argv, args, LOGIN_OPTIONS)}`;
}

/** calls.jsonl's Bun rows only attest Dispatch when Bun was called with the Dispatch bundle. */
export function readBunCredentialInvocation(
  argv: readonly string[],
  brokerMode = false
): CredentialVerdict | undefined {
  if (!dispatchBundle(argv[0])) return undefined;
  const words = argv.map((value) => ({ value, raw: value }));
  const result = readCommand(words, 0, {
    brokerMode,
    allowedDispatchPrefix: true,
    podPosition: true,
    loginPosition: true,
    allowInert: true,
    knownDispatchStart: 1,
  });
  return result === undefined ? undefined : { own: result.own, description: result.description };
}

interface CommandPosition {
  podPosition: boolean;
  loginPosition: boolean;
  allowInert: boolean;
}

function ordinaryDispatch(verb: string | undefined): boolean {
  // The recorded bundle may be from an older checkout with a different verb table.
  return (
    verb !== undefined &&
    verb !== "login" &&
    verb !== "proxy" &&
    (/^[a-z][a-z0-9-]*$/.test(verb) || verb === "--help" || verb === "-h" || verb === "--version")
  );
}

interface CommandContext extends CommandPosition {
  brokerMode: boolean;
  allowedDispatchPrefix: boolean;
  knownDispatchStart?: number;
}

function readCommand(
  words: readonly ShellWord[],
  first: number,
  context: CommandContext
): ReadCredential | undefined {
  const { brokerMode, allowedDispatchPrefix, podPosition, loginPosition, allowInert } = context;
  let { knownDispatchStart } = context;
  const argv = words.map(({ value }) => value);
  const fromLog = knownDispatchStart !== undefined;
  let from = 0;
  let chain = "";
  let brokerProxy: CredentialVerdict | undefined;
  for (;;) {
    const name = plainWord(words[first]);
    const program = name === undefined ? "" : basename(name);
    const forbiddenPrefix = chain !== "" && !allowedDispatchPrefix;
    if (program === "agent-secrets") {
      const result = classifyAgentSecrets(argv, first + 1, first !== from || forbiddenPrefix);
      if (!result.own || forbiddenPrefix || !podPosition)
        return { own: false, description: chain + result.description };
      return { ...result, description: chain + result.description };
    }
    const start = knownDispatchStart ?? directDispatch(words, first);
    if (start === undefined) {
      if (allowInert && neverRuns(words, first)) return brokerProxy;
      const mention = credentialMention(words, from);
      return mention === undefined
        ? brokerProxy
        : { own: false, description: chain + mention.description };
    }

    const verb = argv[start];
    const args = start + 1;
    if (verb === "login") {
      const own = allowedDispatchPrefix && loginPosition && onlyHelp(argv, args);
      return {
        own,
        description: chain + dispatchLoginDescription(argv, args),
      };
    }
    const tool = verb === undefined ? undefined : toolForCommand(verb);
    if (verb !== "proxy") {
      const literalVerb = fromLog ? verb : literalWord(words[start]);
      const ordinary = verb === undefined || ordinaryDispatch(literalVerb);
      const mention = credentialMention(words, from, ordinary ? first : words.length);
      if (mention !== undefined) return { own: false, description: chain + mention.description };
      if (verb !== undefined && literalVerb === undefined) return brokerProxy;
      // Ordinary Dispatch is covered by the HTTP log. Keep positive broker-mode evidence.
      if (!brokerMode) return brokerProxy;
      return {
        own: !forbiddenPrefix,
        description: `${chain}${dispatchDescription(argv, start, tool)} (broker mode)`,
      };
    }

    const separator = argv.indexOf("--", args);
    // Keep proxy options under the word rule, but do not count its known Bun bundle as a mention.
    const inspected =
      fromLog && knownDispatchStart !== undefined
        ? [
            { raw: "dispatch", value: "dispatch" },
            ...words.slice(start, separator === -1 ? undefined : separator),
          ]
        : program === "bun"
          ? [
              ...words.slice(from, first + 1),
              { raw: "dispatch", value: "dispatch" },
              ...words.slice(start, separator === -1 ? undefined : separator),
            ]
          : words.slice(from, separator === -1 ? undefined : separator);
    const mention = credentialMention(inspected);
    if (mention !== undefined) return { own: false, description: chain + mention.description };
    // Classify what was supplied after `--`, even if the real proxy would not run it.
    const hasChild = separator !== -1 && separator + 1 < argv.length;
    const head = `${chain}dispatch proxy${safeArguments(argv, args, PROXY_OPTIONS, hasChild ? separator + 1 : argv.length)}`;
    const description = brokerMode ? `${head} (broker mode)` : head;
    if (brokerMode && !forbiddenPrefix) brokerProxy = { own: true, description };
    if (!hasChild) return brokerProxy;
    chain = `${description} -> `;
    first = from = separator + 1;
    knownDispatchStart = undefined;
  }
}

function commandStart(words: readonly ShellWord[]): number {
  let first = 0;
  while (SHELL_ASSIGNMENT.test(words[first]?.raw ?? "")) first++;
  return first;
}

function transcriptCommand(words: readonly ShellWord[], first: number, position: CommandPosition) {
  const assignment = first === 1 ? words[0]?.value : undefined;
  const brokerMode =
    assignment?.startsWith(BROKER_ASSIGNMENT) === true &&
    assignment.slice(BROKER_ASSIGNMENT.length).trim() === "1";
  return readCommand(words, first, {
    ...position,
    brokerMode,
    allowedDispatchPrefix: first === 0 || brokerMode,
  });
}

const DIRECT_FILTER = /^(?:grep|cut|sort|head|tail|wc|jq)$/;
const DATA_FILTER = /^(?:jq|cut|sort|uniq)$/;
const SHELL = /^(?:bash|sh|dash|ash|ksh|zsh)$/;

function sedFieldEnd(script: string, separator: string, start: number, pattern: boolean): number {
  let bracket = false;
  for (let i = start; i < script.length; i++) {
    const char = script[i];
    if (char === separator && !bracket) return i;
    if (char === "\\") {
      i++;
    } else if (pattern && char === "[" && !bracket) {
      bracket = true;
      if (script[i + 1] === "^") i++;
      if (script[i + 1] === "]") i++;
    } else if (bracket && char === "[") {
      const marker = script.charAt(i + 1);
      if (marker === ":" || marker === "." || marker === "=") {
        i = script.indexOf(`${marker}]`, i + 2);
        if (i === -1) return -1;
        i++;
      }
    } else if (bracket && char === "]") {
      bracket = false;
    }
  }
  return -1;
}

function singleSubstitution(script: string): boolean {
  const separator = script.charAt(1);
  if (
    script[0] !== "s" ||
    separator === "" ||
    separator === "\\" ||
    separator.charCodeAt(0) > 127 ||
    /[\r\n]/.test(script)
  )
    return false;
  const patternEnd = sedFieldEnd(script, separator, 2, true);
  if (patternEnd === -1) return false;
  const replacementEnd = sedFieldEnd(script, separator, patternEnd + 1, false);
  return replacementEnd !== -1 && /^[giI0-9]*$/.test(script.slice(replacementEnd + 1));
}

function narrowSed(words: readonly ShellWord[], first: number): boolean {
  let scripts = 0;
  for (let i = first + 1; i < words.length; i++) {
    const arg = literalWord(words[i]);
    if (arg === "-E" || arg === "-r") continue;
    if (arg === "-e") {
      const script = literalWord(words[++i]);
      if (script === undefined || !singleSubstitution(script)) return false;
      scripts++;
      continue;
    }
    return scripts === 0 && i === words.length - 1 && arg !== undefined && singleSubstitution(arg);
  }
  return scripts > 0;
}

function splitString(words: readonly ShellWord[], first: number): string | undefined {
  if (basename(words[first]?.value ?? "") !== "env") return undefined;
  for (let i = first + 1; i < words.length; i++) {
    const value = words[i]?.value ?? "";
    if (value === "-S" || value === "--split-string") return words[i + 1]?.value;
    if (value.startsWith("-S")) return value.slice(2);
    if (value.startsWith("--split-string=")) return value.slice("--split-string=".length);
    if (!value.startsWith("-") && !SHELL_ASSIGNMENT.test(value)) break;
    if (value === "-u" || value === "--unset" || value === "-C" || value === "--chdir") i++;
  }
  return undefined;
}

interface CommandFlow {
  first: number;
  outputData: boolean;
  neverRuns: boolean;
  inputData: boolean;
  dispatchTextStdin: boolean;
  dataArgsAfter: number;
}

function filterReadsData(words: readonly ShellWord[], first: number): boolean {
  const name = plainWord(words[first]);
  return DATA_FILTER.test(name ?? "") || (name === "sed" && narrowSed(words, first));
}

function dispatchArgumentBoundary(words: readonly ShellWord[], start: number): number {
  let dispatch = start;
  for (;;) {
    const verb = literalWord(words[dispatch]);
    if (verb === undefined) return -1;
    if (verb !== "proxy") return ordinaryDispatch(verb) ? dispatch : -1;
    const separator = words.findIndex((word, i) => i > dispatch && literalWord(word) === "--");
    if (separator === -1 || separator + 1 >= words.length) return -1;
    const first = separator + 1;
    const child = directDispatch(words, first);
    if (child === undefined)
      return neverRuns(words, first) || filterReadsData(words, first) ? first : -1;
    dispatch = child;
  }
}

function commandFlow(command: ShellCommand, outputData: boolean): CommandFlow {
  const { words } = command;
  const first = commandStart(words);
  const inert = neverRuns(words, first);
  const dispatch = directDispatch(words, first);
  const write = dispatch === undefined ? undefined : dispatchWrite(words, dispatch);
  const dataFilter = filterReadsData(words, first);
  const dataArgsAfter =
    dispatch === undefined
      ? inert || dataFilter
        ? first
        : -1
      : dispatchArgumentBoundary(words, dispatch);
  return {
    first,
    outputData:
      outputData &&
      command.targets.every(({ writes, word }) => {
        // A plain `>(...)` target is a receiver, not a file. Each stage of that
        // receiver must also avoid executable input and output redirected to a file.
        if (!writes) return true;
        const process = word.substitutions?.[0];
        return (
          word.value === UNKNOWN_WORD &&
          word.raw.startsWith(">(") &&
          process?.receivesInput === true &&
          process.script.opaque.length === 0 &&
          process.script.pipelines.length > 0 &&
          process.script.pipelines.every(({ commands }) =>
            commands.every((stage) => {
              const flow = commandFlow(stage, true);
              return flow.inputData && flow.outputData;
            })
          )
        );
      }),
    neverRuns: inert,
    inputData: inert || dataFilter || write !== undefined,
    dispatchTextStdin: write?.readsStdin === true,
    dataArgsAfter,
  };
}

function* wordVerdicts(
  word: ShellWord,
  depth: number,
  receivesData: boolean,
  outputData: boolean
): Iterable<ReadCredential> {
  for (const { script, receivesInput } of word.substitutions ?? [])
    yield* scriptVerdicts(script, depth + 1, false, receivesInput ? outputData : receivesData);
  for (const arm of word.alternatives ?? [])
    yield* wordVerdicts(arm, depth, receivesData, outputData);
}

function* inputVerdicts(
  { words, targets, inputs, stdin }: ShellCommand,
  flow: CommandFlow,
  depth: number,
  opaqueInput: boolean
): Iterable<ReadCredential> {
  const inert = !opaqueInput && flow.outputData && flow.neverRuns;
  const program = basename(plainWord(words[flow.first]) ?? "");
  const shellInput = SHELL.test(program);
  for (const input of inputs) {
    const dispatchInput = !opaqueInput && input === stdin && flow.dispatchTextStdin;
    const data = inert || (dispatchInput && flow.outputData);
    if (input.word !== undefined) yield* wordVerdicts(input.word, depth, data, flow.outputData);
    let { text } = input;
    if (input.expand) {
      const parsed = scanHereExpansions(text, depth);
      text = parsed.text;
      for (const expansion of parsed.expansions)
        yield* scriptVerdicts(expansion, depth + 1, false, data);
    }
    if (inert || (dispatchInput && input.quoted)) continue;
    let found = false;
    for (const result of scriptVerdicts(
      scanShell(text, depth + 1),
      depth + 1,
      !shellInput,
      false
    )) {
      found = true;
      yield result;
    }
    if (!found) {
      const mention =
        (input.word === undefined ? undefined : credentialMention([input.word])) ??
        (shellInput ? undefined : credentialMention([{ raw: text, value: text }]));
      if (mention !== undefined) yield mention;
    }
  }
  for (const { word, writes } of targets)
    yield* wordVerdicts(
      word,
      depth,
      !writes && !opaqueInput && flow.outputData && flow.inputData,
      flow.outputData
    );
  if (!inert && targets.length > 0) {
    const mention = credentialMention(targets.map(({ word }) => word));
    if (mention !== undefined) yield mention;
  }
}

function* scriptVerdicts(
  script: ShellScript,
  depth: number,
  opaqueInput = false,
  outputData = true
): Iterable<ReadCredential> {
  for (const expansion of script.expansions) yield* scriptVerdicts(expansion, depth + 1);
  for (const source of script.opaque) {
    const mention = credentialMention([{ raw: source, value: source }]);
    if (mention !== undefined) yield mention;
  }
  for (const { commands, unconditional } of script.pipelines) {
    const flows: CommandFlow[] = new Array(commands.length);
    let safeDestination = outputData;
    let directFilters = true;
    // Read the pipe from its last receiver back to its sources, also across a
    // substitution or compound whose output goes to a receiver outside the pipe.
    for (let i = commands.length - 1; i >= 0; i--) {
      const command = commands[i];
      if (command === undefined) continue;
      const flow = commandFlow(command, safeDestination);
      flows[i] = flow;
      safeDestination = flow.outputData && flow.inputData;
      if (i > 0 && directFilters) {
        const { words } = command;
        directFilters =
          DIRECT_FILTER.test(plainWord(words[0]) ?? "") &&
          words.every((word) => literalWord(word) !== undefined);
      }
    }

    for (let i = 0; i < commands.length; i++) {
      const command = commands[i];
      const flow = flows[i];
      if (command === undefined || flow === undefined) continue;
      const { words } = command;
      for (let j = 0; j < words.length; j++) {
        const word = words[j];
        if (word === undefined) continue;
        const data =
          !opaqueInput && flow.outputData && flow.dataArgsAfter !== -1 && j > flow.dataArgsAfter;
        yield* wordVerdicts(word, depth, data, flow.outputData);
      }
      if (command.group !== undefined)
        yield* scriptVerdicts(command.group, depth + 1, opaqueInput, flow.outputData);

      let result = opaqueInput
        ? credentialMention(words)
        : transcriptCommand(words, flow.first, {
            podPosition: i === 0 && unconditional && directFilters,
            loginPosition: i !== 0 || directFilters,
            allowInert: flow.outputData,
          });
      if (result === undefined) {
        const split = splitString(words, flow.first);
        if (split !== undefined) {
          for (const child of scriptVerdicts(scanShell(split, depth + 1), depth + 1, true, false)) {
            result = { own: false, description: child.description };
            break;
          }
        }
      }
      if (result !== undefined) yield result;
      if (command.inputs.length > 0 || command.targets.length > 0)
        yield* inputVerdicts(command, flow, depth, opaqueInput);
    }
  }
}

export function scanCredentialInvocations(source: string): Iterable<ReadCredential> {
  return scriptVerdicts(scanShell(source), 0);
}
