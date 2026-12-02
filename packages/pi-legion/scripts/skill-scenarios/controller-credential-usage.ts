import path from "node:path";
import {
  COMMANDS_OUTSIDE_THE_SPECS,
  commandFlagTable,
  toolForCommand,
} from "@legion/envoy-client/dispatch-command";

export interface CredentialVerdict {
  own: boolean;
  description: string;
}

interface ReadCredential extends CredentialVerdict {
  /** A direct, passing identity read. A proxy child cannot attest a pod row. */
  directIdentityArgv?: readonly string[];
}

const HELP = { "--help": true, "-h": true };
const ROOT_USAGE = { ...HELP, help: true, "--version": true };
const REDACTED = "[redacted]";
// argv cannot contain a NUL. Bash intake uses it for content that is not read as a literal.
export const UNRESOLVED_SHELL_WORD = "\0";

// A true entry takes a value. A value is redacted even if it looks like a recognized option.
type Options = Readonly<Record<string, boolean>>;
const NO_OPTIONS: Options = {};
const JSON_OPTION = { "--json": false };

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

export const SHELL_ASSIGNMENT = /^[A-Za-z_]\w*\+?=/;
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

function directDispatch(argv: readonly string[], first: number, name: string): number | undefined {
  if (name === "dispatch") return first + 1;
  if (name === "bun" && dispatchBundle(argv[first + 1])) return first + 2;
  return undefined;
}

// These are word boundaries within quoted operands or opaque script text, not command starts.
const MENTION_WORD = /[^\s"';&|()<>`]+|[;&|()<>`]/g;

function credentialMention(argv: readonly string[], from: number): CredentialVerdict | undefined {
  let i = from;
  while (i < argv.length && !/agent-secrets|dispatch/.test(argv[i] ?? "")) i++;
  if (i === argv.length) return undefined;

  const words: string[] = [];
  for (let j = i; j < argv.length; j++) {
    const parts = (argv[j] ?? "").replaceAll(UNRESOLVED_SHELL_WORD, " ").match(MENTION_WORD);
    if (parts === null) words.push("");
    else for (const part of parts) words.push(part);
  }
  for (let i = 0; i < words.length; i++) {
    const word = (words[i] ?? "").replace(SHELL_ASSIGNMENT, "");
    const name = basename(word);
    if (name === "agent-secrets")
      return { own: false, description: classifyAgentSecrets(words, i + 1, true).description };
    if ((name === "dispatch" || dispatchBundle(word)) && words[i + 1] === "login")
      return { own: false, description: dispatchLoginDescription(words, i + 2) };
  }
  return undefined;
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

function dispatchDescription(argv: readonly string[], start: number): string {
  const first = argv[start] ?? "";
  const args = start + 1;
  const spec = toolForCommand(first);
  const rootHelp = first === "--help";
  const known =
    spec !== undefined || rootHelp || COMMANDS_OUTSIDE_THE_SPECS.some(({ name }) => name === first);
  const options =
    spec === undefined || args >= argv.length
      ? NO_OPTIONS
      : Object.fromEntries(
          commandFlagTable(spec).map(({ flag }): [string, boolean] => {
            const end = flag.indexOf(" ");
            return end === -1 ? [flag, false] : [flag.slice(0, end), true];
          })
        );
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
    };
  if (verb === "whoami" || verb === "self") {
    const own =
      !prefixed && (args === argv.length || (args + 1 === argv.length && argv[args] === "--json"));
    const problem = prefixed ? " (prefixed invocation)" : "";
    return {
      own,
      description: `agent-secrets ${verb}${safeArguments(argv, args, JSON_OPTION)}${problem}`,
      ...(own && { directIdentityArgv: argv.slice(start) }),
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

/** Read literal Bash words or a supplied proxy argv. Neither is evaluated. `first` skips only
 * Bash assignments; those words remain available to the fail-closed mention check. */
export function readCredentialInvocation(
  argv: readonly string[],
  first = 0
): ReadCredential | undefined {
  const assignment = first === 1 ? argv[0] : undefined;
  const brokerMode =
    assignment?.startsWith(BROKER_ASSIGNMENT) === true &&
    assignment.slice(BROKER_ASSIGNMENT.length).trim() === "1";
  return readCommand(argv, first, brokerMode, first === 0 || brokerMode);
}

/** calls.jsonl's Bun rows only attest Dispatch when Bun was called with the Dispatch bundle. */
export function readBunCredentialInvocation(
  argv: readonly string[],
  brokerMode = false
): CredentialVerdict | undefined {
  if (!dispatchBundle(argv[0])) return undefined;
  return readCommand(argv, 0, brokerMode, true, 1);
}

function readCommand(
  argv: readonly string[],
  first: number,
  brokerMode: boolean,
  allowedDispatchPrefix: boolean,
  knownDispatchStart?: number
): ReadCredential | undefined {
  let from = 0;
  let chain = "";
  let brokerProxy: CredentialVerdict | undefined;
  for (;;) {
    const name = argv[first] ?? "";
    const literalName = !name.includes(UNRESOLVED_SHELL_WORD);
    const program = basename(name);
    const insideProxy = chain !== "";
    const forbiddenPrefix = insideProxy && !allowedDispatchPrefix;
    if (literalName && program === "agent-secrets") {
      const result = classifyAgentSecrets(argv, first + 1, first !== from || forbiddenPrefix);
      if (!insideProxy) return result;
      return { own: result.own && !forbiddenPrefix, description: chain + result.description };
    }
    const start =
      knownDispatchStart ?? (literalName ? directDispatch(argv, first, program) : undefined);
    if (start === undefined) {
      if (
        Object.hasOwn(INERT, name) ||
        (name === "command" && /^(?:-v|-V)$/.test(argv[first + 1] ?? ""))
      )
        return brokerProxy;
      const mention = credentialMention(argv, from);
      return mention === undefined
        ? brokerProxy
        : { own: false, description: chain + mention.description };
    }

    const verb = argv[start];
    const args = start + 1;
    if (verb === "login")
      return {
        own: allowedDispatchPrefix && onlyHelp(argv, args),
        description: chain + dispatchLoginDescription(argv, args),
      };
    if (verb !== "proxy") {
      // Ordinary Dispatch is covered by the HTTP log. Keep positive broker-mode evidence.
      if (!brokerMode) return brokerProxy;
      return {
        own: !forbiddenPrefix,
        description:
          chain + dispatchDescription(argv, start) + (brokerMode ? " (broker mode)" : ""),
      };
    }

    // Classify what was supplied after `--`, even if the real proxy would not run it.
    const separator = argv.indexOf("--", args);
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
