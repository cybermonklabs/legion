import path from "node:path";
import {
  COMMANDS_OUTSIDE_THE_SPECS,
  commandFlagTable,
  parseProxyArgv,
  toolForCommand,
} from "@legion/envoy-client/dispatch-command";

export interface CredentialInvocation {
  tool: "agent-secrets" | "dispatch";
  argv: readonly string[];
  dispatchBrokerMode?: boolean | undefined;
}

const HELP = { "--help": true, "-h": true };
const GO_HELP = { ...HELP, "-help": true, "--h": true };
const ROOT_USAGE = { ...HELP, help: true, "--version": true };
const REDACTED = "[redacted]";
// argv cannot contain a NUL. Bash intake uses it for content that is not read as a literal.
export const UNRESOLVED_SHELL_WORD = "\0";
const EXEC_OPTIONS = { "--reason": true, "--wait": true, "--ttl": true, "--target": true };
const SECRET_WRITE_OPTIONS = {
  "--owner": true,
  "--tier": true,
  "--type": true,
  "--github-owners": true,
  "--requesters": true,
  "--scopes": true,
  "--admin": true,
  "--project": true,
  "--project-channels": true,
  "--max-grant": true,
  "--default-grant": true,
  "--judge": true,
  "--guidance": true,
  "--proxy": true,
  "--proxy-narrowed": true,
};

// A true entry takes a value. A value is redacted even if it looks like a recognized option.
type Options = Readonly<Record<string, boolean>>;
const NO_OPTIONS: Options = {};
const JSON_OPTION = { "--json": false };

// The tests compare these command names with root help and each own command's flags and arity
// with that command's help. The flag lists separate session options from other identities.
export const AGENT_SECRETS_OWN: Readonly<Record<string, Options>> = {
  whoami: JSON_OPTION,
  self: JSON_OPTION,
  identity: { "--source": false },
  sign: { "--method": true, "--url": true },
  keygen: { "--out": true },
  enroll: {
    "--helper": false,
    "--runtime-id": true,
    "--thumbprint": true,
    "--session-id": true,
    "--projects": true,
  },
  register: { "--wait": true, "--session-id": true, "--projects": true, "--exec": false },
  renew: NO_OPTIONS,
  unenroll: { "--helper": false },
};

export const AGENT_SECRETS_OTHER_FLAGS: Readonly<Record<string, Options>> = {
  sign: { "--enrollment": true },
  enroll: { "--pod": false, "--service": true, "--pod-token-file": true, "--out": true },
  renew: { "--pod-token-file": true, "--sign-in": false },
  unenroll: { "--enrollment": true },
};

export const AGENT_SECRETS_OTHER: Readonly<Record<string, Options>> = {
  request: { "--reason": true, "--ttl": true, "--json": false },
  status: JSON_OPTION,
  cancel: NO_OPTIONS,
  secret: NO_OPTIONS,
  "secret list": JSON_OPTION,
  "secret show": JSON_OPTION,
  "secret create": SECRET_WRITE_OPTIONS,
  "secret retag": SECRET_WRITE_OPTIONS,
  "secret set": NO_OPTIONS,
  "secret delete": NO_OPTIONS,
  "secret restore": NO_OPTIONS,
  grant: NO_OPTIONS,
  "grant list": JSON_OPTION,
  "grant revoke": NO_OPTIONS,
  machine: NO_OPTIONS,
  "machine login": NO_OPTIONS,
  "machine login-status": NO_OPTIONS,
  "machine list": JSON_OPTION,
  "machine revoke": NO_OPTIONS,
  login: NO_OPTIONS,
  "result-grant": NO_OPTIONS,
  revoke: NO_OPTIONS,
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
};

interface Executable {
  name: string;
  basename: string;
  next: number;
  brokerMode: boolean;
}

/** Peel command prefixes without executing anything. Only Bash has shell words and builtins. */
function readExecutable(
  argv: readonly string[],
  start: number,
  brokerMode: boolean,
  decodeShellWord?: (word: string) => string
): Executable | undefined {
  let assignments: "shell" | "wrapper" | undefined = decodeShellWord && "shell";
  for (let i = start; i < argv.length; ) {
    const shellWord = argv[i++] ?? "";
    const name = decodeShellWord?.(shellWord) ?? shellWord;
    if (assignments === "shell" && COMMAND_OPENER.test(shellWord)) continue;
    if (assignments !== undefined && ASSIGNMENT.test(assignments === "shell" ? shellWord : name)) {
      if (name.startsWith(BROKER_ASSIGNMENT))
        brokerMode = name.slice(BROKER_ASSIGNMENT.length).trim() === "1";
      continue;
    }
    const basename = name.slice(name.lastIndexOf("/") + 1);
    const builtin = basename === "command" || basename === "exec";
    const options =
      (!builtin || (decodeShellWord !== undefined && name === basename)) &&
      Object.hasOwn(WRAPPER_OPTIONS, basename)
        ? WRAPPER_OPTIONS[basename]
        : undefined;
    if (options === undefined) return { name, basename, next: i, brokerMode };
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
    assignments = basename === "env" || basename === "sudo" ? "wrapper" : undefined;
  }
  return undefined;
}

interface CredentialPosition {
  tool: CredentialInvocation["tool"];
  start: number;
  brokerMode: boolean;
}

function credentialPosition(
  argv: readonly string[],
  executable: Executable,
  decodeShellWord?: (word: string) => string
): CredentialPosition | undefined {
  const { basename, next, brokerMode } = executable;
  if (basename === "agent-secrets") return { tool: basename, start: next, brokerMode };
  if (basename === "dispatch") return { tool: basename, start: next, brokerMode };
  if (basename === "bun") {
    const word = argv[next] ?? "";
    const bundle = decodeShellWord?.(word) ?? word;
    if (/(?:^|\/)pi-envoy\/dist\/dispatch\.js$/.test(path.posix.normalize(bundle)))
      return { tool: "dispatch", start: next + 1, brokerMode };
  }
  return undefined;
}

export function readCredentialInvocation(
  argv: readonly string[],
  brokerMode = false,
  decodeShellWord?: (word: string) => string
): CredentialInvocation | undefined {
  const executable = readExecutable(argv, 0, brokerMode, decodeShellWord);
  if (executable === undefined) return undefined;
  const position = credentialPosition(argv, executable, decodeShellWord);
  if (position === undefined) return undefined;
  const { tool, start, brokerMode: dispatchBrokerMode } = position;
  // Ordinary Dispatch calls are covered by the HTTP write log. Login is independent of mode.
  const verb = argv[start] ?? "";
  if (tool === "dispatch" && !dispatchBrokerMode && (decodeShellWord?.(verb) ?? verb) !== "login")
    return undefined;
  const args = argv.slice(start);
  if (decodeShellWord !== undefined)
    for (let i = 0; i < args.length; i++) args[i] = decodeShellWord(args[i] ?? "");
  return { tool, argv: args, dispatchBrokerMode };
}

function onlyHelp(argv: readonly string[], start: number, help = HELP): boolean {
  return start === argv.length - 1 && Object.hasOwn(help, argv[start] ?? "");
}

const GO_SINGLE_DASH = /^-(?!-)/;

function safeArguments(
  argv: readonly string[],
  start: number,
  options: Options,
  go = false,
  end = argv.length
): string {
  let description = "";
  for (let i = start; i < end; i++) {
    const arg = argv[i] ?? "";
    if (arg === "--") return `${description} --${` ${REDACTED}`.repeat(end - i - 1)}`;
    if (Object.hasOwn(go ? GO_HELP : HELP, arg)) {
      description += ` ${arg}`;
      continue;
    }
    const equals = arg.indexOf("=");
    const flag = equals === -1 ? arg : arg.slice(0, equals);
    const name = go ? flag.replace(GO_SINGLE_DASH, "--") : flag;
    if (!Object.hasOwn(options, name)) description += ` ${REDACTED}`;
    else if (equals !== -1) description += ` ${flag}=${REDACTED}`;
    else {
      description += ` ${flag}`;
      if (options[name] && i + 1 < end) {
        description += ` ${REDACTED}`;
        i++;
      }
    }
  }
  return description;
}

interface Assessment {
  own: boolean;
  description: string;
  suffix?: string;
  child?: number;
}

function classifyOwnCommand(
  argv: readonly string[],
  start: number,
  command: string,
  ownSessionId: string | undefined
): Assessment {
  let description = `agent-secrets ${command}`;
  const ownFlags = AGENT_SECRETS_OWN[command] ?? NO_OPTIONS;
  const otherFlags = AGENT_SECRETS_OTHER_FLAGS[command] ?? NO_OPTIONS;
  const register = command === "register";
  let own = true;
  let valid = true;
  let exec = false;
  let i = start;
  // Register feeds its argv straight to Go's flag parser: stop at -- or the first operand.
  // Other own commands accept no operands. A flag's value does not start another flag.
  for (; i < argv.length; i++) {
    const arg = argv[i] ?? "";
    if (register) {
      if (arg === "--") {
        description += " --";
        i++;
        break;
      }
      if (!arg.startsWith("-") || arg === "-") break;
    }
    const equals = arg.indexOf("=");
    const flag = equals === -1 ? arg : arg.slice(0, equals);
    const name = flag.replace(GO_SINGLE_DASH, "--");
    const other = Object.hasOwn(otherFlags, name);
    if (!other && !Object.hasOwn(ownFlags, name)) {
      valid = false;
      break;
    }
    const takesValue = (other ? otherFlags : ownFlags)[name];
    own &&= !other;
    if (name === "--session-id") {
      const value = equals === -1 ? argv[i + 1] : arg.slice(equals + 1);
      own &&=
        value !== undefined &&
        value !== "" &&
        value === ownSessionId &&
        !value.includes(UNRESOLVED_SHELL_WORD);
    }
    description += ` ${flag}`;
    if (equals !== -1) {
      description += `=${REDACTED}`;
      if (!takesValue) {
        // The spellings accepted by strconv.ParseBool, which Go's flag parser uses.
        const value = arg.slice(equals + 1);
        if (/^(?:1|[tT]|true|True|TRUE)$/.test(value)) {
          if (name === "--exec") exec = true;
        } else if (/^(?:0|[fF]|false|False|FALSE)$/.test(value)) {
          if (name === "--exec") exec = false;
        } else valid = false;
      }
    } else if (takesValue) {
      if (i + 1 === argv.length) valid = false;
      else {
        description += ` ${REDACTED}`;
        i++;
      }
    } else if (name === "--exec") exec = true;
  }
  if (register && valid && exec && i < argv.length) return { own, description, child: i };
  return {
    own: own && valid && !exec && i === argv.length,
    description: description + ` ${REDACTED}`.repeat(argv.length - i),
  };
}

function classifyDispatch(argv: readonly string[], start: number, brokerMode: boolean): Assessment {
  const first = argv[start] ?? "";
  const args = start + 1;
  if (first === "login")
    return {
      own: onlyHelp(argv, args),
      description: `dispatch login${safeArguments(argv, args, LOGIN_OPTIONS)}`,
    };
  const suffix = brokerMode ? " (broker mode)" : "";
  if (first === "proxy") {
    // The capture has no cwd. Use / to read a relative socket's argv without inspecting files.
    const parsed = parseProxyArgv(argv.slice(args), "/");
    const child =
      brokerMode && parsed.kind === "run" && !parsed.dryRun
        ? argv.length - parsed.command.length
        : undefined;
    return {
      own: brokerMode || parsed.kind === "help",
      description: `dispatch proxy${safeArguments(argv, args, PROXY_OPTIONS, false, child)}`,
      suffix,
      child,
    };
  }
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
  return {
    own: brokerMode || rootHelp || start === argv.length || (known && onlyHelp(argv, args)),
    description: `dispatch${verb}${safeArguments(argv, args, options)}`,
    suffix,
  };
}

function classifyAgentSecrets(
  argv: readonly string[],
  start: number,
  ownSessionId: string | undefined
): Assessment {
  const first = argv[start] ?? "";
  const args = start + 1;
  if (Object.hasOwn(ROOT_USAGE, first))
    return {
      own: args === argv.length,
      description: `agent-secrets ${first}${safeArguments(argv, args, NO_OPTIONS, true)}`,
    };
  const ownCommand = Object.hasOwn(AGENT_SECRETS_OWN, first);
  const otherCommand = !first.includes(" ") && Object.hasOwn(AGENT_SECRETS_OTHER, first);
  const nested = otherCommand ? `${first} ${argv[args] ?? ""}` : "";
  const command = Object.hasOwn(AGENT_SECRETS_OTHER, nested) ? nested : first;
  const flags = args + (command === first ? 0 : 1);
  if ((ownCommand || otherCommand) && onlyHelp(argv, flags, GO_HELP))
    return { own: true, description: `agent-secrets ${command} ${argv[flags]}` };
  if (ownCommand) return classifyOwnCommand(argv, flags, command, ownSessionId);
  // The fallback exec form takes secret names, unlike result-grant's fixed command prefix.
  // Neither is an own call, even if its child would be.
  let separator = -1;
  if (!otherCommand) separator = argv.indexOf("--", start);
  else if (first === "result-grant" && argv[args] === "--") separator = args;
  const child = separator > start && separator + 1 < argv.length ? separator + 1 : undefined;
  const description = otherCommand
    ? `agent-secrets ${command}${safeArguments(argv, flags, AGENT_SECRETS_OTHER[command] ?? NO_OPTIONS, true, child)}`
    : `agent-secrets${safeArguments(argv, start, EXEC_OPTIONS, true, child)}`;
  return { own: false, description, child };
}

/** Classify each executable in a wrapper chain and render evidence without copying values. */
export function classifyCredentialCall(
  { tool, argv, dispatchBrokerMode }: CredentialInvocation,
  ownSessionId?: string
) {
  let position: CredentialPosition = { tool, start: 0, brokerMode: dispatchBrokerMode === true };
  let own = true;
  let description = "";
  for (;;) {
    const { tool, start, brokerMode } = position;
    const call =
      tool === "dispatch"
        ? classifyDispatch(argv, start, brokerMode)
        : classifyAgentSecrets(argv, start, ownSessionId);
    const suffix = call.suffix ?? "";
    own &&= call.own;
    description += call.description;
    if (call.child === undefined) return { own, description: description + suffix };

    const executable = readExecutable(argv, call.child, brokerMode);
    const next = executable && credentialPosition(argv, executable);
    if (next === undefined) {
      const harmless =
        executable?.next === argv.length &&
        (executable.name === "true" ||
          executable.name === "/usr/bin/true" ||
          executable.name === "/bin/true");
      return {
        own: own && harmless,
        description: description + ` ${REDACTED}`.repeat(argv.length - call.child) + suffix,
      };
    }
    description += `${suffix} -> `;
    position = next;
  }
}
