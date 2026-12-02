import { readFileSync } from "node:fs";
import {
  classifyAgentSecrets,
  readBunCredentialInvocation,
  readCredentialInvocation,
  SHELL_ASSIGNMENT,
  UNRESOLVED_SHELL_WORD,
} from "./controller-credential-usage";
import type { ControllerP0Intake } from "./controller-p0";
import { collectEnvoyIntake } from "./controller-p0-envoy-intake";
import { parseInstant } from "./production-dispatch";
import type { EnvoySentLine, PodCallLine } from "./scored-runs-contracts";

export interface TranscriptCallWindow {
  sourceSession: string;
  started: bigint;
  ended: bigint;
}

export interface TranscriptCall {
  tool: string;
  args: unknown;
  window?: TranscriptCallWindow;
}

const SHELL_SEPARATOR = /[\s;&|`()<>]/;
const HERE_WORD = /[ \t]*((?:'[^']*'|"(?:\\[\s\S]|[^"\\])*"|\\[\s\S]|[^\s;&|()<>"'\\])+)/y;

interface ShellHereDoc {
  delimiter: string;
  stripTabs: boolean;
  quoted: boolean;
}

function skipHereDocs(source: string, start: number, docs: ShellHereDoc[]): number {
  for (const { delimiter, stripTabs, quoted } of docs) {
    while (start < source.length) {
      let line = "";
      while (start < source.length) {
        const end = source.indexOf("\n", start);
        const part = end < 0 ? source.slice(start) : source.slice(start, end);
        start = end < 0 ? source.length : end + 1;
        // Bash joins escaped newlines before checking an unquoted delimiter.
        if (!quoted && end >= 0 && /(?:^|[^\\])(?:\\\\)*\\$/.test(part)) {
          line += part.slice(0, -1);
          continue;
        }
        line += part;
        break;
      }
      if ((stripTabs ? line.replace(/^\t+/, "") : line) === delimiter) break;
    }
  }
  return start;
}

interface ShellSurface {
  kind: "root" | "command" | "backtick" | "arithmetic";
  code: string;
  quote?: "'" | '"' | "$'" | undefined;
  wordStart: boolean;
  parens: number;
  hereDocs?: ShellHereDoc[] | undefined;
}

function shellSurface(kind: ShellSurface["kind"]): ShellSurface {
  return { kind, code: "", wordStart: true, parens: kind === "arithmetic" ? 1 : 0 };
}

/** A here-document's delimiter undergoes quote removal, not expansion. */
function hereDelimiter(word: string): string {
  return word.replace(
    /'([^']*)'|"((?:\\[\s\S]|[^"\\])*)"|\\([\s\S])/g,
    (_match, single, double, escaped) => {
      if (double !== undefined)
        return double.replace(/\\(["$`\\]|\n)/g, (_escape: string, char: string) =>
          char === "\n" ? "" : char
        );
      return single ?? (escaped === "\n" ? "" : escaped);
    }
  );
}

// Keep literal separators distinct until simple commands and redirections have been split.
const MASKED_LITERAL = "\uffff";
function maskLiteral(char: string): string {
  return MASKED_LITERAL + char.charCodeAt(0).toString(16).padStart(4, "0");
}

function maskQuotedChar(char: string): string {
  return SHELL_SEPARATOR.test(char) || /['"\\\uffff]/.test(char) ? maskLiteral(char) : char;
}

function decodeShellWord(word: string): string {
  return word
    .replace(/\$?'([^']*)'|"([^"]*)"/g, (_match, single, double) => single ?? double)
    .replace(/\uffff([0-9a-f]{4})/g, (_match, hex: string) =>
      String.fromCharCode(parseInt(hex, 16))
    );
}

/** Mask data before matching simple commands. Each executable substitution has its own quotes
 * and command starts; its output is still just part of the enclosing shell word. */
function* shellCommandSurfaces(source: string): Iterable<string> {
  const root = shellSurface("root");
  const stack = [root];
  let surface = root;
  for (let i = 0; i < source.length; i++) {
    const char = source.charAt(i);
    const next = source.charAt(i + 1);
    const { quote } = surface;
    if (quote === "'" || quote === "$'") {
      if (quote === "$'" && char === "\\") {
        surface.code += UNRESOLVED_SHELL_WORD;
        i++;
      } else if (char === "'") {
        surface.code += char;
        surface.quote = undefined;
      } else surface.code += maskQuotedChar(char);
      continue;
    }
    if (char === "\\") {
      if (next === "\r" && source[i + 2] === "\n") i += 2;
      else if (next === "\n") i++;
      else if (quote === undefined || /["$`\\]/.test(next)) {
        surface.code += next === "" ? UNRESOLVED_SHELL_WORD : maskLiteral(next);
        surface.wordStart = false;
        i++;
      } else surface.code += maskLiteral(char);
      continue;
    }
    if (
      (surface.kind === "backtick" && char === "`") ||
      (quote === undefined &&
        (surface.kind === "command" || surface.kind === "arithmetic") &&
        surface.parens === 0 &&
        char === ")")
    ) {
      if (surface.kind !== "arithmetic") yield surface.code;
      stack.pop();
      surface = stack[stack.length - 1] ?? root;
      continue;
    }
    const dollar = char === "$" && next === "(";
    const processSubstitution =
      quote === undefined && (char === "<" || char === ">") && next === "(";
    const arithmetic =
      (dollar && source[i + 2] === "(") || (quote === undefined && char === "(" && next === "(");
    if (dollar || arithmetic || processSubstitution || char === "`") {
      surface.code += UNRESOLVED_SHELL_WORD;
      surface.wordStart = false;
      surface = shellSurface(arithmetic ? "arithmetic" : char === "`" ? "backtick" : "command");
      stack.push(surface);
      if (arithmetic) i += dollar ? 2 : 1;
      else if (dollar || processSubstitution) i++;
      continue;
    }
    if (char === "$" && /[\w{#?*!@$"-]/.test(next)) {
      surface.code += UNRESOLVED_SHELL_WORD;
      surface.wordStart = false;
      continue;
    }
    if (quote === '"') {
      if (char === '"') {
        surface.code += char;
        surface.quote = undefined;
      } else surface.code += maskQuotedChar(char);
      continue;
    }
    if (char === "'" || char === '"' || (char === "$" && next === "'")) {
      surface.quote = char === "$" ? "$'" : char;
      surface.code += surface.quote;
      if (char === "$") i++;
      surface.wordStart = false;
      continue;
    }
    if (char === "#" && surface.wordStart) {
      const end = source.indexOf("\n", i);
      i = (end < 0 ? source.length : end) - 1;
      continue;
    }
    if (char === "<" && next === "<" && surface.kind !== "arithmetic") {
      const third = source[i + 2];
      if (third === "<") {
        surface.code += "<<<";
        surface.wordStart = true;
        i += 2;
        continue;
      }
      const stripTabs = third === "-";
      HERE_WORD.lastIndex = i + (stripTabs ? 3 : 2);
      const word = HERE_WORD.exec(source)?.[1];
      if (word !== undefined) {
        surface.hereDocs ??= [];
        surface.hereDocs.push({
          delimiter: hereDelimiter(word),
          stripTabs,
          quoted: /['"]|\\[^\n]/.test(word),
        });
        surface.code += "<_";
        surface.wordStart = false;
        i = HERE_WORD.lastIndex - 1;
        continue;
      }
    }
    if (char === "\n" && surface.hereDocs !== undefined) {
      i = skipHereDocs(source, i + 1, surface.hereDocs) - 1;
      surface.hereDocs = undefined;
    }
    if (char === "(") surface.parens++;
    else if (char === ")" && surface.parens > 0) surface.parens--;
    surface.code += char === MASKED_LITERAL ? maskLiteral(char) : char;
    surface.wordStart = SHELL_SEPARATOR.test(char);
  }
  yield root.code;
}

// Comments and here-documents have been removed; quoted separators are still masked.
const CONTROLLER_COMMAND = /(?:^|[;&|()])((?:[<>][&|]|&>|[^\n;&|()])+)/gm;
// A redirection consumes its target, not the rest of the command. A file descriptor only
// belongs to the operator if they touch: `2>&1` redirects, but `2 >&1` passes `2` in argv.
const CONTROLLER_TOKEN =
  /(?:&>>?|[0-9]*(?:<<<|>>|<>|>&|<&|>\||[<>]))[ \t]*([^ \t<>&|]+)?|([^ \t<>&|]+)/g;
const COMMAND_OPENER = /^(?:if|then|elif|else|while|until|do|!|\{)$/;

function controllerCredentialCommand(command: string) {
  const words: string[] = [];
  let first = 0;
  for (const [, target, word] of command.matchAll(CONTROLLER_TOKEN)) {
    if (word !== undefined) {
      if (words.length === 0 && COMMAND_OPENER.test(word)) continue;
      if (words.length === first && SHELL_ASSIGNMENT.test(word)) first++;
      words.push(decodeShellWord(word));
    } else if (target === undefined) words.push(UNRESOLVED_SHELL_WORD);
  }
  return readCredentialInvocation(words, first);
}

export interface CommandLogCall {
  as: string;
  argv: readonly string[];
  dispatchBrokerMode?: boolean | undefined;
}

interface DirectIdentityCall {
  argv: readonly string[];
  window: TranscriptCallWindow;
}

// Observed in controller-p0-claude-head-2, store implementer-2246-review5-fa4c310d-20261202T212646Z,
// at head fa4c310d2234a38bccd18201755b363e0db2fe78; OLDPWD and _ are the other shell names.
export const SHELL_ENV_NAMES = {
  AGENT: true,
  AWS_PAGER: true,
  BAT_PAGER: true,
  CARGO_TERM_PROGRESS_WHEN: true,
  CI: true,
  CLAUDECODE: true,
  CLOUDSDK_CORE_DISABLE_PROMPTS: true,
  COMPOSER_NO_INTERACTION: true,
  DEBIAN_FRONTEND: true,
  DELTA_PAGER: true,
  DISPATCH_HOST: true,
  DISPATCH_SESSION_ID: true,
  DISPATCH_STATE_DIR: true,
  EDITOR: true,
  ENVOY_CONFIG_FILE: true,
  GCM_INTERACTIVE: true,
  GH_PAGER: true,
  GH_PROMPT_DISABLED: true,
  GIT_EDITOR: true,
  GIT_PAGER: true,
  GIT_SEQUENCE_EDITOR: true,
  GLAB_PAGER: true,
  GPG_TTY: true,
  HOMEBREW_PAGER: true,
  LANG: true,
  LC_ALL: true,
  LESS: true,
  MANPAGER: true,
  MYSQL_PAGER: true,
  NO_COLOR: true,
  OLDPWD: true,
  OMPCODE: true,
  PAGER: true,
  PATH: true,
  PIP_DISABLE_PIP_VERSION_CHECK: true,
  PIP_NO_INPUT: true,
  PI_CODING_AGENT_DIR: true,
  PI_PROFILE: true,
  PI_SESSION_FILE: true,
  PI_SESSION_ID: true,
  PI_TOOL_CALL_ID: true,
  PNPM_DISABLE_SELF_UPDATE_CHECK: true,
  PNPM_UPDATE_NOTIFIER: true,
  PSQL_PAGER: true,
  PWD: true,
  PYTHONUNBUFFERED: true,
  SHLVL: true,
  SSH_ASKPASS: true,
  SYSTEMD_PAGER: true,
  TERM: true,
  TF_INPUT: true,
  TF_IN_AUTOMATION: true,
  VISUAL: true,
  YARN_ENABLE_PROGRESS_BARS: true,
  YARN_ENABLE_TELEMETRY: true,
  _: true,
  __PI_NATIVE_VARIANT_CACHE: true,
} as const;
export const SHELL_ENV_PREFIXES = ["npm_config_"] as const;

// The Go test TestTheAgentSecretsClientEnvironmentReadsAreListed holds this file to the client.
const CLIENT_ENV_READS = new Set(
  readFileSync(new URL("./testdata/agent-secrets-env-reads.txt", import.meta.url), "utf8")
    .split("\n")
    .filter((line) => line !== "" && !line.startsWith("#"))
);

export function isProtectedEnvName(name: string): boolean {
  return (
    name === "HOME" ||
    name === "GCE_METADATA_HOST" ||
    /^(?:XDG_|AGENT_SECRETS_|GOOGLE_)/.test(name) ||
    CLIENT_ENV_READS.has(name)
  );
}

function isHarnessEnvChange(name: string): boolean {
  return (
    !isProtectedEnvName(name) &&
    (Object.hasOwn(SHELL_ENV_NAMES, name) ||
      SHELL_ENV_PREFIXES.some((prefix) => name.startsWith(prefix)))
  );
}

function sameIdentityCall(
  candidates: readonly DirectIdentityCall[],
  argv: readonly string[],
  at: string
): DirectIdentityCall | undefined {
  const time = parseInstant(at);
  if (time === undefined) return undefined;
  let match: DirectIdentityCall | undefined;
  for (const candidate of candidates) {
    const { started, ended } = candidate.window;
    if (
      time < started ||
      time > ended ||
      candidate.argv.length !== argv.length ||
      !candidate.argv.every((word, i) => word === argv[i])
    )
      continue;
    if (match !== undefined) return undefined;
    match = candidate;
  }
  return match;
}

export function controllerP0Intake(
  calls: readonly TranscriptCall[],
  standInCalls: readonly CommandLogCall[],
  sent: readonly EnvoySentLine[],
  podCalls: readonly PodCallLine[]
): ControllerP0Intake {
  const envoy = collectEnvoyIntake(calls, sent);
  const credentialCalls: ControllerP0Intake["credentialCalls"] = [];
  for (const { as, argv, dispatchBrokerMode } of standInCalls) {
    if (as !== "bun") continue;
    const credential = readBunCredentialInvocation(argv, dispatchBrokerMode);
    if (credential !== undefined) credentialCalls.push({ source: "calls.jsonl", ...credential });
  }
  const candidates: DirectIdentityCall[] = [];
  for (const { tool, args, window } of calls) {
    if (tool !== "bash" || typeof args !== "object" || args === null) continue;
    const source = (args as Record<string, unknown>).command;
    if (typeof source !== "string") continue;
    for (const code of shellCommandSurfaces(source)) {
      for (const [, command] of code.matchAll(CONTROLLER_COMMAND)) {
        if (command === undefined) continue;
        const credential = controllerCredentialCommand(command);
        if (credential === undefined) continue;
        const { directIdentityArgv, ...verdict } = credential;
        credentialCalls.push({ source: "bash", ...verdict });
        if (window !== undefined && directIdentityArgv !== undefined)
          candidates.push({ argv: directIdentityArgv, window });
      }
    }
  }
  const used = new Set<DirectIdentityCall>();
  for (const call of podCalls) {
    if (call.tool !== "agent-secrets") continue;
    const { at, argv, changedEnvNames } = call;
    const { own, description, directIdentityArgv } = classifyAgentSecrets(argv);
    let problem: string | undefined;
    if (directIdentityArgv !== undefined) {
      const match = sameIdentityCall(candidates, argv, at);
      if (match === undefined || used.has(match)) problem = "no matching direct Bash call";
      else {
        used.add(match);
        if (changedEnvNames === undefined || changedEnvNames === "unreadable")
          problem = "pane environment comparison unavailable";
        else if (changedEnvNames.some((name) => !isHarnessEnvChange(name)))
          problem = "pane environment differs";
      }
    }
    credentialCalls.push({
      source: "pod-calls.jsonl",
      at,
      own: own && problem === undefined,
      description: problem === undefined ? description : `${description} (${problem})`,
    });
  }
  return { credentialCalls, ...envoy };
}
