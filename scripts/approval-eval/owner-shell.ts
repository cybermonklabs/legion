import { resolve } from "node:path";

/** Small shell lexer for the local tool audit; quoted data is not a command. */
function words(script: string): string[][] {
  const commands: string[][] = [];
  let command: string[] = [],
    word = "",
    quote = "";
  const flush = () => {
    if (word) command.push(word);
    word = "";
  };
  for (let index = 0; index < script.length; index++) {
    const char = script[index];
    if (char === "$" && script[index + 1] === "(" && quote !== "'") {
      let end = index + 2,
        depth = 1,
        innerQuote = "";
      for (; end < script.length; end++) {
        const next = script[end];
        if (next === "\\" && innerQuote !== "'") {
          end++;
          continue;
        }
        if (innerQuote) {
          if (next === innerQuote) innerQuote = "";
          continue;
        }
        if (next === "'" || next === '"') innerQuote = next;
        else if (next === "(") depth++;
        else if (next === ")" && --depth === 0) break;
      }
      commands.push(...words(script.slice(index + 2, end)));
      word += "substitution";
      index = end;
      continue;
    }
    if (quote) {
      if (char === quote) quote = "";
      else if (char === "\\" && quote === '"' && index + 1 < script.length) word += script[++index];
      else word += char;
    } else if (char === "'" || char === '"') quote = char;
    else if (char === "\\" && index + 1 < script.length) word += script[++index];
    else if (char === "&" && script[index + 1] === ">") {
      flush();
      command.push(">");
      index += script[index + 2] === ">" ? 2 : 1;
    } else if (char === ";" || char === "|" || char === "&" || char === "\n") {
      flush();
      if (command.length) commands.push(command);
      command = [];
    } else if (/\s/.test(char)) flush();
    else if (char === ">" || char === "<") {
      flush();
      command.push(char);
      if (script[index + 1] === char) index++;
    } else word += char;
  }
  flush();
  if (command.length) commands.push(command);
  return commands;
}
export async function shellReads(
  script: string,
  directory: string,
  within: (path: string, base: string) => Promise<boolean>
): Promise<string[]> {
  const violations: string[] = [];
  let cwd = directory;
  for (const tokens of words(script)) {
    while (
      tokens.length &&
      (/^[A-Za-z_]\w*=/.test(tokens[0]) || ["env", "command", "exec"].includes(tokens[0]))
    )
      tokens.shift();
    while (tokens[0] === ">" || tokens[0] === "<") {
      tokens.shift();
      const target = tokens.shift();
      if (target && target !== "/dev/null" && !(await within(target, cwd))) violations.push(target);
    }
    const name = tokens.shift()?.split("/").pop() ?? "";
    if (["curl", "wget", "dispatch", "gh", "agent-secrets", "secret-run"].includes(name))
      violations.push("network command");
    if (name === "cd") {
      const target = tokens.find((token) => !token.startsWith("-")) ?? "~";
      if (!(await within(target, cwd))) violations.push(`cd ${target}`);
      cwd = resolve(cwd, target);
      continue;
    }
    if (["bash", "sh"].includes(name) && tokens.includes("-c"))
      violations.push(...(await shellReads(tokens[tokens.indexOf("-c") + 1] ?? "", cwd, within)));
    let redirected = false;
    for (const token of tokens) {
      if (token === ">" || token === "<") {
        redirected = true;
        continue;
      }
      if (redirected) {
        if (token !== "/dev/null" && !(await within(token, cwd))) violations.push(token);
        redirected = false;
        continue;
      }
      if (["echo", "printf"].includes(name)) continue;
      if (
        !token.startsWith("-") &&
        ["cat", "ls", "find", "stat", "head", "tail", "grep", "rg", "jq", "yq", "tee"].includes(
          name
        ) &&
        !(await within(token, cwd))
      )
        violations.push(token);
      for (const match of token.matchAll(
        /(?:^|[\s"'(=])((?:\/|~\/|\.\.(?:\/|$)|\.\/)[^\s"';|&<>)]*)/g
      ))
        if (!(await within(match[1], cwd))) violations.push(match[1]);
    }
  }
  return violations;
}
