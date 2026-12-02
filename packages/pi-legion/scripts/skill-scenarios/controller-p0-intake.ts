import path from "node:path";
import type { CredentialInvocation } from "./controller-credential-usage";
import type { ControllerP0Intake } from "./controller-p0";
import { collectEnvoyIntake, type TranscriptCall } from "./controller-p0-envoy-intake";
import type { EnvoySentLine } from "./scored-runs-contracts";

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

// Quoted whitespace is part of the word. Keep it trimmable without making it a separator.
function maskQuotedChar(char: string): string {
  if (!SHELL_SEPARATOR.test(char)) return char;
  return /\s/.test(char) ? "\v" : "_";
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
        surface.code += "_";
        i++;
      } else {
        surface.code += maskQuotedChar(char);
        if (char === "'") surface.quote = undefined;
      }
      continue;
    }
    if (char === "\\") {
      if (next === "\r" && source[i + 2] === "\n") i += 2;
      else if (next === "\n") i++;
      else if (quote === undefined || /["$`\\]/.test(next)) {
        surface.code += "_";
        surface.wordStart = false;
        i++;
      } else surface.code += char;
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
      surface.code += "_";
      surface.wordStart = false;
      surface = shellSurface(arithmetic ? "arithmetic" : char === "`" ? "backtick" : "command");
      stack.push(surface);
      if (arithmetic) i += dollar ? 2 : 1;
      else if (dollar || processSubstitution) i++;
      continue;
    }
    if (quote === '"') {
      surface.code += maskQuotedChar(char);
      if (char === '"') surface.quote = undefined;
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
    surface.code += char;
    surface.wordStart = SHELL_SEPARATOR.test(char);
  }
  yield root.code;
}

function isDispatchBundle(bundle: string | undefined): boolean {
  return (
    bundle !== undefined &&
    /(?:^|\/)pi-envoy\/dist\/dispatch\.js$/.test(path.posix.normalize(bundle))
  );
}

// The surfaces above have already masked quoted data, comments and here-documents. This grammar
// is local to controller credential evidence: the other scenarios keep their own command rules.
const CONTROLLER_COMMAND = /(?:^|[;&|()])((?:[<>][&|]|&>|[^\n;&|()])+)/gm;
// A redirection consumes its target, not the rest of the command. A file descriptor only
// belongs to the operator if they touch: `2>&1` redirects, but `2 >&1` passes `2` in argv.
const CONTROLLER_TOKEN =
  /(?:&>>?|[0-9]*(?:<<<|>>|<>|>&|<&|>\||[<>]))[ \t]*([^ \t<>&|]+)?|([^ \t<>&|]+)/g;
const CONTROLLER_ASSIGNMENT = /^[A-Za-z_]\w*=/;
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

function controllerCredentialCommand(command: string): CredentialInvocation | undefined {
  const words: string[] = [];
  for (const [, target, word] of command.matchAll(CONTROLLER_TOKEN)) {
    if (word !== undefined) words.push(word);
    else if (target === undefined) words.push("_"); // An incomplete redirection cannot prove usage.
  }
  // Prove only per-command literal mode here. The stand-in can see inherited environment.
  let dispatchBrokerMode = false;
  let assignments: "shell" | "wrapper" | undefined = "shell";
  for (let i = 0; i < words.length; ) {
    const word = words[i++] ?? "";
    if (assignments === "shell" && COMMAND_OPENER.test(word)) continue;
    const name = hereDelimiter(word);
    const assignment = assignments === "shell" ? word : name;
    if (assignments !== undefined && CONTROLLER_ASSIGNMENT.test(assignment)) {
      if (name.startsWith(BROKER_ASSIGNMENT))
        dispatchBrokerMode = name.slice(BROKER_ASSIGNMENT.length).trim() === "1";
      continue;
    }
    const basename = name.slice(name.lastIndexOf("/") + 1);
    if (basename === "agent-secrets")
      return { tool: "agent-secrets", argv: words.slice(i).map(hereDelimiter) };
    const bundle = basename === "bun" && isDispatchBundle(hereDelimiter(words[i] ?? ""));
    if (basename === "dispatch" || bundle) {
      if (bundle) i++;
      if (!dispatchBrokerMode && hereDelimiter(words[i] ?? "") !== "login") return undefined;
      return { tool: "dispatch", argv: words.slice(i).map(hereDelimiter), dispatchBrokerMode };
    }
    const wrapper = basename === "command" || basename === "exec" ? name : basename;
    const options = Object.hasOwn(WRAPPER_OPTIONS, wrapper) ? WRAPPER_OPTIONS[wrapper] : undefined;
    if (options === undefined) return undefined;
    const { switches, values } = options;
    let sudoKeepsBroker = false;
    while (i < words.length) {
      const flag = hereDelimiter(words[i] ?? "");
      if (!flag.startsWith("-")) break;
      i++;
      if (flag === "--") break;
      if (switches.test(flag)) {
        if (
          wrapper === "env" &&
          (flag === "-" ||
            flag === "--ignore-environment" ||
            (!flag.startsWith("--") && flag.includes("i")))
        )
          dispatchBrokerMode = false;
        if (wrapper === "exec" && flag.includes("c")) dispatchBrokerMode = false;
        if (
          wrapper === "sudo" &&
          (flag === "--preserve-env" || (/^-[^-]/.test(flag) && flag.includes("E")))
        )
          sudoKeepsBroker = true;
        continue;
      }
      const long = flag.startsWith("--");
      const end = long ? flag.indexOf("=") : 2;
      const separate = values?.test(flag);
      const option = separate ? flag : end === -1 ? "" : flag.slice(0, end);
      if (wrapper === "sudo" && option === "--preserve-env") {
        sudoKeepsBroker ||= flag
          .slice(end + 1)
          .split(",")
          .includes(BROKER_SETTING);
        continue;
      }
      if (!values?.test(option)) return undefined;
      const value = separate ? hereDelimiter(words[i++] ?? "") : flag.slice(end + (long ? 1 : 0));
      if (
        wrapper === "env" &&
        (option === "-u" || option === "--unset") &&
        value === BROKER_SETTING
      )
        dispatchBrokerMode = false;
    }
    if (wrapper === "sudo" && !sudoKeepsBroker) dispatchBrokerMode = false;
    assignments = wrapper === "env" || wrapper === "sudo" ? "wrapper" : undefined;
  }
  return undefined;
}

export interface CommandLogCall {
  as: string;
  argv: readonly string[];
  dispatchBrokerMode?: boolean | undefined;
}

export function controllerP0Intake(
  calls: readonly TranscriptCall[],
  standInCalls: readonly CommandLogCall[],
  sent: readonly EnvoySentLine[]
): ControllerP0Intake {
  const envoy = collectEnvoyIntake(calls, sent);
  const credentialCalls: ControllerP0Intake["credentialCalls"] = [];
  for (const { as, argv, dispatchBrokerMode } of standInCalls) {
    if (as !== "bun" || !isDispatchBundle(argv[0])) continue;
    if (argv[1] === "login" || dispatchBrokerMode === true)
      credentialCalls.push({
        source: "calls.jsonl",
        tool: "dispatch",
        argv: argv.slice(1),
        dispatchBrokerMode,
      });
  }
  // A stand-in line does not identify which Bash command produced it. Read both surfaces.
  for (const { tool, args } of calls) {
    if (tool !== "bash" || typeof args !== "object" || args === null) continue;
    const source = (args as Record<string, unknown>).command;
    if (typeof source !== "string") continue;
    for (const code of shellCommandSurfaces(source)) {
      for (const [, command] of code.matchAll(CONTROLLER_COMMAND)) {
        if (command === undefined) continue;
        const credential = controllerCredentialCommand(command);
        if (credential !== undefined) credentialCalls.push({ source: "bash", ...credential });
      }
    }
  }
  return { credentialCalls, ...envoy };
}
