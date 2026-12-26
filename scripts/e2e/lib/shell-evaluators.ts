/** Word operations shared by syntax readers and the expanded-word source walk. */
export interface EvaluatorWords<Word> {
  literal(word: Word | undefined): string | undefined;
  leading(word: Word): string;
  oneWord(word: Word): boolean;
  text(text: string): Word;
}

const shells = /^(?:.*\/)?(?:bash|sh|dash|zsh|ksh|mksh)$/;

/** Whether a command can evaluate text or turn input into commands. */
export const runsText = (name: string): boolean =>
  shells.test(name) || ["eval", "trap", "mapfile", "readarray", "xargs"].includes(name);

/** Evaluator and dispatch names that a computed command word may name. */
export const evaluatorNames = [
  "eval",
  "trap",
  "mapfile",
  "readarray",
  "bash",
  "sh",
  "dash",
  "zsh",
  "ksh",
  "mksh",
  "command",
  "builtin",
  ".",
  "source",
] as const;

/** The command past builtin/command, or no command for command -v and -V. */
export function commandAt(literals: readonly (string | undefined)[]): number | undefined {
  let first = 0;
  for (;;) {
    if (literals[first] === "builtin") first++;
    else if (literals[first] === "command") {
      first++;
      for (; /^-[pvV]+$/.test(literals[first] ?? ""); first++)
        if (/[vV]/.test(literals[first] ?? "")) return undefined;
      if (literals[first] === "--") first++;
    } else return first;
  }
}

/** Builtin operands and the -C callback, with option clusters and attached operands decoded. */
export function operandsOf<Word>(
  words: readonly Word[],
  takes: string,
  flags: string,
  adapter: EvaluatorWords<Word>,
  array?: string
): { targets: Word[]; callback?: Word } | undefined {
  const targets: Word[] = [];
  let callback: Word | undefined;
  let at = 0;
  for (; at < words.length; at++) {
    const option = adapter.literal(words[at]);
    if (option === "--") {
      at++;
      break;
    }
    if (option === undefined) return undefined;
    if (!option.startsWith("-") || option === "-") break;
    for (let letter = 1; letter < option.length; letter++) {
      const flag = option[letter] ?? "";
      if (flags.includes(flag)) continue;
      if (!takes.includes(flag)) return undefined;
      const glued = option.slice(letter + 1);
      const argument = glued === "" ? words[++at] : undefined;
      if (flag === array) {
        if (argument === undefined && glued === "") return undefined;
        targets.push(argument ?? adapter.text(glued));
      }
      if (flag === "C") callback = argument ?? adapter.text(glued);
      break;
    }
  }
  return { targets: [...targets, ...words.slice(at)], callback };
}

const runners: Readonly<
  Record<
    string,
    { takes: string; flags: string; longTakes: string[]; long: string[]; operands: number }
  >
> = {
  env: {
    takes: "uCS",
    flags: "i0v",
    longTakes: ["unset", "chdir", "split-string"],
    long: [
      "ignore-environment",
      "null",
      "debug",
      "list-signal-handling",
      "default-signal",
      "ignore-signal",
      "block-signal",
    ],
    operands: 0,
  },
  exec: { takes: "a", flags: "cl", longTakes: [], long: [], operands: 0 },
  nice: { takes: "n", flags: "0123456789", longTakes: ["adjustment"], long: [], operands: 0 },
  nohup: { takes: "", flags: "", longTakes: [], long: [], operands: 0 },
  setsid: { takes: "", flags: "cfw", longTakes: [], long: ["ctty", "fork", "wait"], operands: 0 },
  timeout: {
    takes: "sk",
    flags: "v",
    longTakes: ["signal", "kill-after"],
    long: ["preserve-status", "foreground", "verbose"],
    operands: 1,
  },
};

function runnerCommand<Word>(
  args: readonly Word[],
  literals: readonly (string | undefined)[],
  at: number,
  adapter: EvaluatorWords<Word>
): number | "split" | undefined {
  const name = (literals[at] ?? "").replace(/^.*\//, "");
  const runner = runners[name];
  if (runner === undefined) return undefined;
  let next = at + 1;
  for (; next < args.length; next++) {
    const literal = literals[next];
    const option = literal ?? adapter.leading(args[next] as Word);
    if (option === "--") {
      if (literal === undefined) return undefined;
      next++;
      break;
    }
    if (name === "env" && option === "-" && literal !== undefined) continue;
    if (!option.startsWith("-") || option === "-") {
      if (literal === undefined) return undefined;
      break;
    }
    if (option.startsWith("--")) {
      const long = option.slice(2).split("=")[0] ?? "";
      if (
        name === "env" &&
        long === "split-string" &&
        (literal !== undefined || option.includes("="))
      )
        return "split";
      if (literal === undefined) return undefined;
      if (runner.longTakes.includes(long)) {
        if (!option.includes("=")) next++;
        continue;
      }
      if (runner.long.includes(long)) continue;
      return undefined;
    }
    for (let letter = 1; letter < option.length; letter++) {
      const flag = option[letter] ?? "";
      if (runner.flags.includes(flag)) continue;
      if (!runner.takes.includes(flag)) return undefined;
      if (name === "env" && flag === "S") return "split";
      if (literal === undefined) return undefined;
      if (letter + 1 === option.length) next++;
      break;
    }
    if (literal === undefined) return undefined;
  }
  for (let operand = 0; operand < runner.operands; operand++, next++) {
    const word = args[next];
    if (word === undefined || !adapter.oneWord(word)) return undefined;
  }
  if (name === "env")
    for (; next < args.length; next++) {
      const word = args[next] as Word;
      if (!/^[A-Za-z_][A-Za-z0-9_]*=/.test(adapter.leading(word))) break;
      if (!adapter.oneWord(word)) return undefined;
    }
  return next;
}

/** A shell program or unread evaluator input found in a command's words. */
export type Program<Word> =
  | { kind: "string"; command: string; text: Word; args: readonly Word[]; own: boolean }
  | { kind: "stdin"; command: string }
  | { kind: "xargs" }
  | { kind: "split"; command: string }
  | { kind: "word"; word: Word };

/** Evaluator inputs at command positions, runner positions and forwarded shell arguments. */
export function programsOf<Word>(
  args: readonly Word[],
  adapter: EvaluatorWords<Word>
): Program<Word>[] {
  const literals = args.map((word) => adapter.literal(word));
  const first = commandAt(literals);
  if (first === undefined) return [];
  const found: Program<Word>[] = [];
  const candidates: number[] = [];
  for (let at = first; at < args.length; ) {
    candidates.push(at);
    const next = runnerCommand(args, literals, at, adapter);
    if (next === "split") {
      found.push({ kind: "split", command: `${literals[at]} -S` });
      break;
    }
    if (next === undefined) {
      if (runners[(literals[at] ?? "").replace(/^.*\//, "")] !== undefined)
        for (let later = at + 1; later < args.length; later++) candidates.push(later);
      break;
    }
    const skip = commandAt(literals.slice(next));
    if (skip === undefined) break;
    at = next + skip;
  }
  const shellAt = (at: number): void => {
    let next = at + 1;
    let string = false;
    let stdin = false;
    for (; next < args.length; next++) {
      const option = literals[next];
      if (option === undefined || option === "-" || !/^[-+]/.test(option)) break;
      if (option === "--") {
        next++;
        break;
      }
      if (option.startsWith("--")) {
        if (option === "--rcfile" || option === "--init-file") next++;
        continue;
      }
      if (option.includes("c")) string = true;
      if (option.includes("s")) stdin = true;
      if (/[oO]/.test(option)) next++;
    }
    const operand = args[next];
    const command = literals[at] ?? "a command word that may be a shell, with";
    if (string && operand !== undefined)
      found.push({ kind: "string", command, text: operand, args: args.slice(next + 1), own: true });
    else if (!string && (stdin || operand === undefined)) found.push({ kind: "stdin", command });
  };
  for (const at of candidates) {
    const word = args[at] as Word;
    const name = (literals[at] ?? "").replace(/^.*\//, "");
    if (literals[at] === undefined) {
      found.push({ kind: "word", word });
      if (/^-[A-Za-z]*c/.test(literals[at + 1] ?? "")) shellAt(at);
      continue;
    }
    if (name === "xargs") found.push({ kind: "xargs" });
    if (name === "trap") {
      const text = literals[at + 1] === "--" ? at + 2 : at + 1;
      const given = literals[text];
      if (args[text] !== undefined && given !== "-" && !/^-[lp]$/.test(given ?? ""))
        found.push({
          kind: "string",
          command: name,
          text: args[text] as Word,
          args: [],
          own: false,
        });
    }
    if (name === "mapfile" || name === "readarray") {
      const callback = operandsOf(args.slice(at + 1), "dnOsuCc", "t", adapter)?.callback;
      if (callback !== undefined)
        found.push({ kind: "string", command: name, text: callback, args: [], own: false });
    }
    if (shells.test(name)) shellAt(at);
  }
  for (let at = first + 1; at < args.length; at++)
    if (
      !candidates.includes(at) &&
      shells.test((literals[at] ?? "").replace(/^.*\//, "")) &&
      /^-[A-Za-z]*c/.test(literals[at + 1] ?? "")
    )
      shellAt(at);
  return found;
}
