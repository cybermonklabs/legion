import {
  COMMANDS_OUTSIDE_THE_SPECS,
  commandFlagTable,
  toolForCommand,
} from "@legion/envoy-client/dispatch-command";

export interface CredentialInvocation {
  tool: "agent-secrets" | "dispatch";
  argv: readonly string[];
  dispatchBrokerMode?: boolean | undefined;
}

const HELP = { "--help": true, "-h": true };
const ROOT_USAGE = { ...HELP, help: true, "--version": true };
const REDACTED = "[redacted]";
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

// Decision 9 classifies the installed client's command forms. T45 holds both lists to its help.
export const AGENT_SECRETS_OWN: Readonly<Record<string, Options>> = {
  whoami: JSON_OPTION,
  self: JSON_OPTION,
  identity: { "--source": false },
  sign: { "--method": true, "--url": true, "--enrollment": true },
  keygen: { "--out": true },
  enroll: {
    "--helper": false,
    "--pod": false,
    "--service": true,
    "--pod-token-file": true,
    "--out": true,
    "--runtime-id": true,
    "--thumbprint": true,
    "--session-id": true,
    "--projects": true,
  },
  register: { "--wait": true, "--session-id": true, "--projects": true, "--exec": false },
  renew: { "--pod-token-file": true, "--sign-in": false },
  unenroll: { "--helper": false, "--enrollment": true },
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

function onlyHelp(argv: readonly string[], start: number): boolean {
  return start === argv.length - 1 && Object.hasOwn(HELP, argv[start] ?? "");
}

function safeArguments(argv: readonly string[], start: number, options: Options): string {
  let description = "";
  let ended = false;
  for (let i = start; i < argv.length; i++) {
    const arg = argv[i] ?? "";
    if (ended) description += ` ${REDACTED}`;
    else if (arg === "--") {
      description += " --";
      ended = true;
    } else if (Object.hasOwn(HELP, arg)) description += ` ${arg}`;
    else {
      const equals = arg.indexOf("=");
      const flag = equals === -1 ? arg : arg.slice(0, equals);
      if (!Object.hasOwn(options, flag)) description += ` ${REDACTED}`;
      else if (equals !== -1) description += ` ${flag}=${REDACTED}`;
      else {
        description += ` ${flag}`;
        if (options[flag] && i + 1 < argv.length) {
          description += ` ${REDACTED}`;
          i++;
        }
      }
    }
  }
  return description;
}

/** Classify an observed credential-tool call and render evidence without copying values. */
export function classifyCredentialCall({ tool, argv, dispatchBrokerMode }: CredentialInvocation) {
  const first = argv[0] ?? "";
  if (tool === "dispatch") {
    if (first === "login")
      return {
        own: onlyHelp(argv, 1),
        description: `dispatch login${safeArguments(argv, 1, LOGIN_OPTIONS)}`,
      };
    const spec = toolForCommand(first);
    const known =
      spec !== undefined || COMMANDS_OUTSIDE_THE_SPECS.some(({ name }) => name === first);
    const options =
      spec === undefined || argv.length < 2
        ? NO_OPTIONS
        : Object.fromEntries(
            commandFlagTable(spec).map(({ flag }): [string, boolean] => {
              const end = flag.indexOf(" ");
              return end === -1 ? [flag, false] : [flag.slice(0, end), true];
            })
          );
    const verb = argv.length === 0 ? "" : ` ${known ? first : REDACTED}`;
    const own = dispatchBrokerMode === true;
    const mode = own ? " (broker mode)" : "";
    return { own, description: `dispatch${verb}${safeArguments(argv, 1, options)}${mode}` };
  }
  const rootUsage = Object.hasOwn(ROOT_USAGE, first);
  if (argv.length === 1 && rootUsage) return { own: true, description: `agent-secrets ${first}` };
  const ownCommand = Object.hasOwn(AGENT_SECRETS_OWN, first);
  const otherCommand = !first.includes(" ") && Object.hasOwn(AGENT_SECRETS_OTHER, first);
  const nested = otherCommand ? `${first} ${argv[1] ?? ""}` : "";
  const hasNested = Object.hasOwn(AGENT_SECRETS_OTHER, nested);
  const known = ownCommand || otherCommand;
  const start = hasNested ? 2 : 1;
  const command = hasNested ? nested : first;
  const verb = argv.length === 0 ? "" : ` ${known || rootUsage ? command : REDACTED}`;
  const options = ownCommand
    ? AGENT_SECRETS_OWN[command]
    : otherCommand
      ? AGENT_SECRETS_OTHER[command]
      : EXEC_OPTIONS;
  return {
    own: ownCommand || (known && onlyHelp(argv, start)),
    description: `agent-secrets${verb}${safeArguments(argv, start, options ?? NO_OPTIONS)}`,
  };
}
