import path from "node:path";
import { DISPATCH_API_METHODS } from "@legion/contracts/dispatch-tools";
import {
  COMMANDS_OUTSIDE_THE_SPECS,
  commandFlagTable,
  toolForCommand,
} from "@legion/envoy-client/dispatch-command";
import {
  plainWord,
  quotedText,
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
  pipelineHead?: true;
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
};

function basename(word: string): string {
  return word.slice(word.lastIndexOf("/") + 1);
}

function dispatchBundle(word = ""): boolean {
  return (
    word.endsWith("dispatch.js") && path.posix.normalize(word).endsWith("pi-envoy/dist/dispatch.js")
  );
}

function directDispatch(name: string, first: number, bundle?: string): number | undefined {
  if (name === "dispatch") return first + 1;
  if (name === "bun" && dispatchBundle(bundle)) return first + 2;
  return undefined;
}

// Split within an operand for mentions only. None of these pieces authorizes a command.
const MENTION_WORD = /[^\s"';&|()<>`]+/g;
const JOINED_VALUE = /^(?:[A-Za-z_]\w*\+?=|--[^=\s]+=|-[A-Za-z](?=.))/;

function credentialMention(values: Iterable<string>): CredentialVerdict | undefined {
  let words: string[] | undefined;
  for (const value of values) {
    if (words === undefined && !/agent-secrets|dispatch/.test(value)) continue;
    for (const [part] of value.replaceAll(UNKNOWN_WORD, " ").matchAll(MENTION_WORD)) {
      const prefix = JOINED_VALUE.exec(part)?.[0];
      if (prefix !== undefined && /agent-secrets|dispatch\.js/.test(prefix))
        return {
          own: false,
          description: prefix.includes("agent-secrets")
            ? "agent-secrets mention"
            : "dispatch.js mention",
        };
      let word = prefix === undefined ? part : part.slice(prefix.length);
      // Stripping an option's prefix may cut through the very substring we need to find.
      if (
        prefix !== undefined &&
        ((part.includes("agent-secrets") && !word.includes("agent-secrets")) ||
          (part.includes("dispatch.js") && !word.includes("dispatch.js")))
      )
        word = part;
      if (words === undefined && !/agent-secrets|dispatch/.test(word)) continue;
      words ??= [];
      words.push(word);
    }
  }
  if (words === undefined) return undefined;
  const lastLogin = words.lastIndexOf("login");
  for (let i = 0; i < words.length; i++) {
    const word = words[i] ?? "";
    const name = basename(word);
    if (name === "agent-secrets")
      return { own: false, description: classifyAgentSecrets(words, i + 1, true).description };
    if (word.includes("agent-secrets")) return { own: false, description: "agent-secrets mention" };
    if (name === "dispatch" || word.includes("dispatch.js")) {
      if (i < lastLogin) {
        const login = words.indexOf("login", i + 1);
        return { own: false, description: dispatchLoginDescription(words, login + 1) };
      }
      if (word.includes("dispatch.js")) return { own: false, description: "dispatch.js mention" };
    }
  }
  return undefined;
}

function* wordValues(words: readonly ShellWord[], from = 0): Iterable<string> {
  for (let i = from; i < words.length; i++) {
    const word = words[i];
    if (word === undefined) continue;
    yield word.value;
    if (word.alternatives !== undefined) yield* word.alternatives;
  }
}

function neverRuns(words: readonly ShellWord[], first: number): boolean {
  const name = plainWord(words[first]);
  return (
    name !== undefined &&
    (Object.hasOwn(INERT, name) ||
      (name === "command" && /^(?:-v|-V)$/.test(words[first + 1]?.value ?? "")))
  );
}

// Only operands carrying write text can be exempt, not issue keys, file paths or other flags.
// The CLI supplies the value-taking flags; the writes log judges the text that arrived.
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

function dispatchData(
  words: readonly ShellWord[],
  start: number,
  tool: string | undefined,
  fromLog: boolean
) {
  const verb = words[start]?.value ?? "";
  const fields = WRITE_TEXT[verb];
  if (tool === undefined || fields === undefined) return undefined;
  const options = dispatchOptions(tool);
  let operands: Set<number> | undefined;
  let stdin: "text" | "other" | undefined;
  let apiWrite = false;
  for (let i = start + 1; i < words.length; i++) {
    const argument = words[i];
    if (argument === undefined) continue;
    const equals = argument.value.indexOf("=");
    const flag = equals < 0 ? argument.value : argument.value.slice(0, equals);
    if (options[flag] !== true) continue;
    const valueIndex = equals < 0 ? i + 1 : i;
    const value = words[valueIndex];
    if (value === undefined || (equals < 0 && value.value.startsWith("--"))) continue;
    if (equals < 0) i++;
    const operand = equals < 0 ? value.value : value.value.slice(equals + 1);
    if (flag === "--method") apiWrite = DISPATCH_API_METHODS.some((method) => method === operand);
    const field = flag.slice(2).replace(/(?:-json)?-file$|-json$/, "");
    const text = fields.includes(field);
    if (flag.endsWith("-file")) {
      if (operand === "-" && stdin === undefined) stdin = text ? "text" : "other";
    } else if (text) {
      if (!fromLog) {
        const { raw } = value;
        const quoted =
          equals < 0
            ? quotedText(raw)
            : raw.startsWith(`${flag}=`) && quotedText(raw.slice(equals + 1));
        if (!quoted) continue;
      }
      operands ??= new Set();
      operands.add(valueIndex);
    }
  }
  if (verb === "api" && !apiWrite) return undefined;
  return { operands, readsStdin: stdin === "text" };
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
      pipelineHead: true,
    };
  if (verb === "whoami" || verb === "self") {
    const own =
      !prefixed && (args === argv.length || (args + 1 === argv.length && argv[args] === "--json"));
    const problem = prefixed ? " (prefixed invocation)" : "";
    return {
      own,
      description: `agent-secrets ${verb}${safeArguments(argv, args, JSON_OPTION)}${problem}`,
      ...(own && { podArgv: argv.slice(start), identity: true, pipelineHead: true }),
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
    allowInert: true,
    knownDispatchStart: 1,
  });
  return result === undefined ? undefined : { own: result.own, description: result.description };
}

interface CommandPosition {
  podPosition: boolean;
  allowInert: boolean;
}

const INDIRECT_POSITION: CommandPosition = { podPosition: false, allowInert: false };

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
  const { brokerMode, allowedDispatchPrefix, podPosition, allowInert } = context;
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
    const start = knownDispatchStart ?? directDispatch(program, first, argv[first + 1]);
    if (start === undefined) {
      if (allowInert && neverRuns(words, first)) return brokerProxy;
      const mention = credentialMention(wordValues(words, from));
      return mention === undefined
        ? brokerProxy
        : { own: false, description: chain + mention.description };
    }

    const verb = argv[start];
    const args = start + 1;
    if (verb === "login") {
      const own = allowedDispatchPrefix && onlyHelp(argv, args);
      return {
        own,
        description: chain + dispatchLoginDescription(argv, args),
        ...(own && { pipelineHead: true }),
      };
    }
    const separator = verb === "proxy" ? argv.indexOf("--", args) : -1;
    const tool = verb === undefined ? undefined : toolForCommand(verb);
    const data = dispatchData(words, start, tool, fromLog);
    const inspected = words
      .slice(from, separator === -1 ? words.length : separator)
      .filter((_, index) => !data?.operands?.has(from + index));
    // A recognized bundle is the Dispatch program, not an opaque dispatch.js operand.
    if (fromLog && knownDispatchStart !== undefined)
      inspected[0] = { value: "dispatch", raw: "dispatch" };
    else if (program === "bun")
      inspected[first - from + 1] = { value: "dispatch", raw: "dispatch" };
    const mention = credentialMention(wordValues(inspected));
    if (mention !== undefined) return { own: false, description: chain + mention.description };

    if (verb !== "proxy") {
      // Ordinary Dispatch is covered by the HTTP log. Keep positive broker-mode evidence.
      if (!brokerMode) return brokerProxy;
      return {
        own: !forbiddenPrefix,
        description: `${chain}${dispatchDescription(argv, start, tool)} (broker mode)`,
      };
    }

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

const FILTER = /^(?:grep|cut|sort|head|tail|wc|jq)$/;
const SHELL = /^(?:bash|sh|dash|ash|ksh|zsh)$/;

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

function* inputVerdicts(
  { words, targets, inputs, stdin }: ShellCommand,
  first: number,
  inert: boolean,
  depth: number
): Iterable<ReadCredential> {
  const program = basename(plainWord(words[first]) ?? "");
  const start = stdin?.quoted ? directDispatch(program, first, words[first + 1]?.value) : undefined;
  const verb = start === undefined ? undefined : words[start]?.value;
  const readsStdin =
    start !== undefined &&
    verb !== undefined &&
    dispatchData(words, start, toolForCommand(verb), false)?.readsStdin;
  for (const input of inputs) {
    let { text } = input;
    if (input.expand) {
      const parsed = scanHereExpansions(text, depth);
      text = parsed.text;
      for (const expansion of parsed.expansions) yield* scriptVerdicts(expansion, depth + 1);
    }
    if (inert || (readsStdin && input === stdin)) continue;
    const opaque = !SHELL.test(program);
    let found = false;
    for (const result of scriptVerdicts(scanShell(text, depth + 1), depth + 1, opaque)) {
      found = true;
      yield result;
    }
    if (!found && opaque) {
      const mention = credentialMention([text]);
      if (mention !== undefined) yield mention;
    }
  }
  if (!inert) {
    const mention = credentialMention(wordValues(targets));
    if (mention !== undefined) yield mention;
  }
}

function* scriptVerdicts(
  script: ShellScript,
  depth: number,
  opaqueInput = false
): Iterable<ReadCredential> {
  for (const expansion of script.expansions) yield* scriptVerdicts(expansion, depth + 1);
  for (const source of script.opaque) {
    const mention = credentialMention([source]);
    if (mention !== undefined) yield mention;
  }
  for (const { commands, unconditional } of script.pipelines) {
    const [head, ...filters] = commands;
    if (head === undefined) continue;
    const first = commandStart(head.words);
    const safeFilters = filters.every(
      ({ words }) =>
        FILTER.test(plainWord(words[0]) ?? "") &&
        words.every(({ value }) => !value.includes(UNKNOWN_WORD))
    );
    const read = opaqueInput
      ? undefined
      : transcriptCommand(head.words, first, {
          podPosition: unconditional && safeFilters,
          allowInert: true,
        });
    const approved =
      filters.length === 0 ||
      (safeFilters && (neverRuns(head.words, first) || read?.pipelineHead === true));

    for (let i = 0; i < commands.length; i++) {
      const command = commands[i];
      if (command === undefined) continue;
      const commandFirst = i === 0 ? first : commandStart(command.words);
      const inert = approved && (i > 0 || neverRuns(command.words, commandFirst));
      const split = splitString(command.words, commandFirst);
      let result: ReadCredential | undefined;
      if (opaqueInput) {
        result = credentialMention(wordValues(command.words));
      } else if (i === 0) {
        result =
          !approved && read?.own !== false
            ? transcriptCommand(head.words, first, INDIRECT_POSITION)
            : read;
        if (!approved && result?.pipelineHead)
          result = { own: false, description: result.description };
      } else if (!inert) result = transcriptCommand(command.words, commandFirst, INDIRECT_POSITION);
      if (result === undefined && split !== undefined) {
        for (const child of scriptVerdicts(scanShell(split, depth + 1), depth + 1, true)) {
          result = { own: false, description: child.description };
          break;
        }
      }
      if (result !== undefined) yield result;
      if (command.inputs.length > 0 || command.targets.length > 0)
        yield* inputVerdicts(command, commandFirst, !opaqueInput && inert, depth);
    }
  }
}

export function scanCredentialInvocations(source: string): Iterable<ReadCredential> {
  return scriptVerdicts(scanShell(source), 0);
}
