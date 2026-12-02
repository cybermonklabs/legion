export type CredentialCommand = "agent-secrets" | "dispatch login";

// agent-secrets' command and group names come from packages/envoy/cmd/cipher/{main,secret}.go.
// --version is an option, not a subcommand taking help.
const COMMANDS: Record<string, true | readonly string[]> = {
  "result-grant": true,
  keygen: true,
  enroll: true,
  unenroll: true,
  login: true,
  register: true,
  identity: true,
  renew: true,
  request: true,
  status: true,
  cancel: true,
  revoke: true,
  self: true,
  whoami: true,
  sign: true,
  machine: ["login", "login-status", "list", "revoke"],
  grant: ["list", "revoke"],
  secret: ["list", "show", "create", "set", "retag", "delete", "restore"],
};

/** Render arguments only for an exact usage read. Other calls may carry credential operands. */
export function credentialUsage(
  tool: CredentialCommand,
  argv: readonly string[]
): string | undefined {
  const flag = argv.at(-1);
  const helpFlag = flag === "--help" || flag === "-h";
  if (argv.length === 1) {
    if (!helpFlag && !(tool === "agent-secrets" && flag === "help")) return undefined;
  } else {
    if (tool !== "agent-secrets" || !helpFlag) return undefined;
    const [first = "", second = ""] = argv;
    if (!Object.hasOwn(COMMANDS, first)) return undefined;
    const forms = COMMANDS[first];
    if (argv.length !== 2 && (argv.length !== 3 || forms === true || !forms?.includes(second)))
      return undefined;
  }
  return `${tool} ${argv.join(" ")}`;
}
