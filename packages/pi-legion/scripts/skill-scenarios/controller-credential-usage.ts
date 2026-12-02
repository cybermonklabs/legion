import path from "node:path";
import {
  COMMANDS_OUTSIDE_THE_SPECS,
  commandFlagTable,
  parseProxyArgv,
  toolForCommand,
} from "@legion/envoy-client/dispatch-command";
import type { IdentityEnvDiffers } from "./scored-runs-contracts";

export interface CredentialInvocation {
  tool: "agent-secrets" | "dispatch";
  argv: readonly string[];
  dispatchBrokerMode?: boolean | undefined;
  prefixed?: boolean;
  identityEnvDiffers?: IdentityEnvDiffers | undefined;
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

const ASSIGNMENT = /^[A-Za-z_]\w*=/;
const SHELL_ASSIGNMENT = /^[A-Za-z_]\w*\+?=/;
const BROKER_SETTING = "DISPATCH_TOKEN_BROKER";
const BROKER_ASSIGNMENT = `${BROKER_SETTING}=`;
const COMMAND_OPENER = /^(?:if|then|elif|else|while|until|do|!|\{)$/;
const WRAPPER_OPTIONS: Record<string, { switches: RegExp; values?: RegExp }> = {
  command: { switches: /^-p$/ },
  exec: { switches: /^-[cl]+$/, values: /^-a$/ },
  env: {
    switches: /^(?:-|-[iv]+|--ignore-environment|--debug)$/,
    values: /^(?:-[uC]|--unset|--chdir)$/,
  },
  sudo: {
    switches:
      /^(?:-[AbEHknPS]+|--(?:askpass|background|preserve-env|reset-timestamp|non-interactive|stdin|set-home))$/,
    values:
      /^(?:-[ugChpRTD]|--(?:user|group|close-from|host|prompt|chroot|command-timeout|chdir))$/,
  },
  doas: { switches: /^-[nLs]+$/, values: /^-u$/ },
  runuser: {
    switches: /^(?:-|-[lmp]+|--login|--preserve-environment)$/,
    values: /^(?:-[ugG]|--(?:user|group|supp-group))$/,
  },
};

interface Executable {
  name: string;
  argv: readonly string[];
  basename: string;
  next: number;
  brokerMode: boolean;
  prefixed: boolean;
}

/** su's command is its script, not its user operand. Read a literal simple command only. */
function suCommand(
  argv: readonly string[],
  start: number,
  decodeShellWord: (word: string) => string
): string[] | undefined {
  for (let i = start; i < argv.length; i++) {
    const word = decodeShellWord(argv[i] ?? "");
    if (word === "--" || word === "--help" || word === "--version") return undefined;
    let script: string | undefined;
    if (word === "-c" || word === "--command") script = decodeShellWord(argv[i + 1] ?? "");
    else if (word.startsWith("--command=")) script = word.slice("--command=".length);
    else if (word.startsWith("-c")) script = word.slice(2);
    else if (/^(?:-[gsGw]|--(?:group|supp-group|shell|whitelist-environment))$/.test(word)) i++;
    if (script !== undefined)
      return script.includes(UNRESOLVED_SHELL_WORD)
        ? undefined
        : (script.match(/\S+/g) ?? undefined);
  }
  return undefined;
}

/** Peel command prefixes without executing anything. Only Bash has shell words and builtins. */
function readExecutable(
  argv: readonly string[],
  start: number,
  brokerMode: boolean,
  decodeShellWord?: (word: string) => string
): Executable | undefined {
  let assignments: "shell" | "wrapper" | undefined = decodeShellWord && "shell";
  let prefixed = false;
  for (let i = start; i < argv.length; ) {
    const shellWord = argv[i++] ?? "";
    const name = decodeShellWord?.(shellWord) ?? shellWord;
    if (assignments === "shell" && COMMAND_OPENER.test(shellWord)) continue;
    const assigned =
      assignments === "shell"
        ? SHELL_ASSIGNMENT.test(shellWord)
        : assignments === "wrapper" && ASSIGNMENT.test(name);
    if (assigned) {
      prefixed = true;
      if (name.startsWith(BROKER_ASSIGNMENT))
        brokerMode = name.slice(BROKER_ASSIGNMENT.length).trim() === "1";
      continue;
    }
    const basename = name.slice(name.lastIndexOf("/") + 1);
    if (basename === "su") {
      // A proxy gets argv, not Bash source. Its shell-running child stays opaque.
      if (decodeShellWord === undefined) return undefined;
      const command = suCommand(argv, i, decodeShellWord);
      if (command === undefined) return undefined;
      argv = command;
      i = 0;
      assignments = "shell";
      brokerMode = false;
      prefixed = true;
      continue;
    }
    const builtin = basename === "command" || basename === "exec";
    const options =
      (!builtin || (decodeShellWord !== undefined && name === basename)) &&
      Object.hasOwn(WRAPPER_OPTIONS, basename)
        ? WRAPPER_OPTIONS[basename]
        : undefined;
    if (options === undefined) return { name, argv, basename, next: i, brokerMode, prefixed };
    prefixed = true;
    const { switches, values } = options;
    let sudoKeepsBroker = false;
    while (i < argv.length) {
      const word = argv[i] ?? "";
      const flag = decodeShellWord?.(word) ?? word;
      if (!flag.startsWith("-")) break;
      i++;
      if (flag === "--") break;
      if (switches.test(flag)) {
        if (
          basename === "env" &&
          (flag === "-" ||
            flag === "--ignore-environment" ||
            (!flag.startsWith("--") && flag.includes("i")))
        )
          brokerMode = false;
        if (basename === "exec" && flag.includes("c")) brokerMode = false;
        if (
          basename === "sudo" &&
          (flag === "--preserve-env" || (/^-[^-]/.test(flag) && flag.includes("E")))
        )
          sudoKeepsBroker = true;
        continue;
      }
      const long = flag.startsWith("--");
      const end = long ? flag.indexOf("=") : 2;
      const separate = values?.test(flag);
      const option = separate ? flag : end === -1 ? "" : flag.slice(0, end);
      if (basename === "sudo" && option === "--preserve-env") {
        sudoKeepsBroker ||= flag
          .slice(end + 1)
          .split(",")
          .includes(BROKER_SETTING);
        continue;
      }
      if (!values?.test(option)) return undefined;
      const wordValue = separate ? (argv[i++] ?? "") : flag.slice(end + (long ? 1 : 0));
      const value = separate ? (decodeShellWord?.(wordValue) ?? wordValue) : wordValue;
      if (
        basename === "env" &&
        (option === "-u" || option === "--unset") &&
        value === BROKER_SETTING
      )
        brokerMode = false;
    }
    if (basename === "sudo" && !sudoKeepsBroker) brokerMode = false;
    if (basename === "doas" || basename === "runuser") brokerMode = false;
    assignments = basename === "env" || basename === "sudo" ? "wrapper" : undefined;
  }
  return undefined;
}

interface CredentialPosition {
  tool: CredentialInvocation["tool"];
  start: number;
  brokerMode: boolean;
  argv: readonly string[];
  prefixed: boolean;
}

function credentialPosition(
  { argv, basename, next, brokerMode, prefixed }: Executable,
  decodeShellWord?: (word: string) => string
): CredentialPosition | undefined {
  if (basename === "agent-secrets" || basename === "dispatch")
    return { tool: basename, start: next, brokerMode, argv, prefixed };
  if (basename === "bun") {
    const word = argv[next] ?? "";
    const bundle = decodeShellWord?.(word) ?? word;
    if (/(?:^|\/)pi-envoy\/dist\/dispatch\.js$/.test(path.posix.normalize(bundle)))
      return { tool: "dispatch", start: next + 1, brokerMode, argv, prefixed };
  }
  return undefined;
}

function readDispatchKind(verb: string | undefined, brokerMode: boolean) {
  if (verb === "login" || verb === "proxy") return verb;
  return brokerMode ? "broker" : undefined;
}

export function readCredentialInvocation(
  argv: readonly string[],
  brokerMode = false,
  decodeShellWord?: (word: string) => string
): CredentialInvocation | undefined {
  const executable = readExecutable(argv, 0, brokerMode, decodeShellWord);
  if (executable === undefined) return undefined;
  const position = credentialPosition(executable, decodeShellWord);
  if (position === undefined) return undefined;
  const { tool, start, brokerMode: dispatchBrokerMode, prefixed } = position;
  // The HTTP log covers ordinary unscoped Dispatch. A proxy may still have a credential child.
  const verb = position.argv[start] ?? "";
  if (
    tool === "dispatch" &&
    readDispatchKind(decodeShellWord?.(verb) ?? verb, dispatchBrokerMode) === undefined
  )
    return undefined;
  const args = position.argv.slice(start);
  if (decodeShellWord !== undefined)
    for (let i = 0; i < args.length; i++) args[i] = decodeShellWord(args[i] ?? "");
  return { tool, argv: args, dispatchBrokerMode, prefixed };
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
  return `dispatch${verb}${safeArguments(argv, args, options)} (broker mode)`;
}

function classifyAgentSecrets(
  { argv, start, prefixed }: CredentialPosition,
  identityEnvDiffers: IdentityEnvDiffers | undefined
) {
  const verb = argv[start] ?? "";
  const args = start + 1;
  if (Object.hasOwn(ROOT_USAGE, verb))
    return {
      own: true,
      description: `agent-secrets ${verb}${` ${REDACTED}`.repeat(argv.length - args)}`,
    };
  if (verb === "whoami" || verb === "self") {
    const ownArgs = args === argv.length || (args + 1 === argv.length && argv[args] === "--json");
    let problem = "";
    if (prefixed) problem = " (prefixed invocation)";
    else if (identityEnvDiffers === "unreadable") problem = " (pane environment unreadable)";
    else if (identityEnvDiffers !== undefined && Object.values(identityEnvDiffers).some(Boolean))
      problem = " (identity environment differs)";
    return {
      own: ownArgs && problem === "",
      description: `agent-secrets ${verb}${safeArguments(argv, args, JSON_OPTION)}${problem}`,
    };
  }
  const description = Object.hasOwn(KNOWN_SECRET_FAILURES, verb)
    ? `agent-secrets ${verb}${safeArguments(argv, args, NO_OPTIONS)}`
    : `agent-secrets${safeArguments(argv, start, NO_OPTIONS)}`;
  return { own: false, description };
}

/** Score the captured argv only. Failed agent-secrets calls never delegate to their tail. */
export function classifyCredentialCall(call: CredentialInvocation) {
  let position: CredentialPosition = {
    tool: call.tool,
    start: 0,
    argv: call.argv,
    brokerMode: call.dispatchBrokerMode === true,
    prefixed: call.prefixed === true,
  };
  let chain = "";
  let lastBrokerProxy: string | undefined;
  for (;;) {
    const { tool, start, argv, brokerMode } = position;
    if (tool === "agent-secrets") {
      const credential = classifyAgentSecrets(position, call.identityEnvDiffers);
      return { own: credential.own, description: chain + credential.description };
    }
    const args = start + 1;
    const kind = readDispatchKind(argv[start], brokerMode);
    if (kind === undefined) break;
    if (kind === "login")
      return {
        own: onlyHelp(argv, args),
        description: `${chain}dispatch login${safeArguments(argv, args, LOGIN_OPTIONS)}`,
      };
    if (kind === "broker")
      return { own: true, description: chain + dispatchDescription(argv, start) };

    // The capture has no cwd. Use / to check a relative socket's argv without opening files.
    const parsed = parseProxyArgv(argv.slice(args), "/");
    const separator = argv.indexOf("--", args);
    const child = separator + 1;
    const nonExecuting = parsed.kind === "help" || (parsed.kind === "run" && parsed.dryRun);
    const readChild = !nonExecuting && separator !== -1 && child < argv.length;
    const head = `${chain}dispatch proxy${safeArguments(argv, args, PROXY_OPTIONS, readChild ? child : argv.length)}`;
    const suffix = brokerMode ? " (broker mode)" : "";
    if (brokerMode) lastBrokerProxy = head + suffix;
    if (!readChild) break;

    // Read the tail even if the proxy cannot start (for example, without broker mode).
    const executable = readExecutable(argv, child, brokerMode);
    const next = executable && credentialPosition(executable);
    if (next === undefined) {
      if (
        executable !== undefined &&
        executable.next === executable.argv.length &&
        /^(?:(?:\/usr)?\/bin\/)?true$/.test(executable.name)
      )
        break;
      return {
        own: false,
        description: head + ` ${REDACTED}`.repeat(argv.length - child) + suffix,
      };
    }
    chain = `${head}${suffix} -> `;
    position = next;
  }
  return lastBrokerProxy === undefined ? undefined : { own: true, description: lastBrokerProxy };
}
