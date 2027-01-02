import { readFileSync } from "node:fs";

type Call = { parameters: string[]; body: string };

const afterCall = (sql: string, open: number) => {
  let depth = 0;
  let from = open + 1;
  const given: string[] = [];
  for (let at = open; at < sql.length; at++) {
    const letter = sql[at];
    if (letter === "'") at = sql.indexOf("'", at + 1);
    else if (letter === "(" || letter === "[") depth++;
    else if (letter === ")" || letter === "]") {
      if (--depth === 0) return { given: [...given, sql.slice(from, at)], end: at + 1 };
    } else if (letter === "," && depth === 1) {
      given.push(sql.slice(from, at));
      from = at + 1;
    }
  }
  throw new Error(`a call does not end: ${sql.slice(open, open + 80)}`);
};

/** The functions that the migrations make, for a database that does not have them: each call becomes a select of the body. */
export const expanded = (migrations: string[]) => {
  const functions = new Map<string, Call>();
  const made =
    /create function public\.(\w+)\(([^)]*)\) returns [\w[\]]+\nlanguage sql (?:immutable|stable)[^\n]*\nreturn ([\s\S]*?);\n/g;
  for (const file of migrations)
    for (const [, name, parameters, body] of readFileSync(file, "utf8").matchAll(made))
      functions.set(name as string, {
        parameters: (parameters as string)
          .split(",")
          .map((one) => one.trim().split(" ")[0] as string),
        body: body as string,
      });
  const call = new RegExp(`(?:\\bpublic\\.)?\\b(${[...functions.keys()].join("|")})\\(`);
  const expand = (sql: string): string => {
    const found = call.exec(sql);
    if (!found) return sql;
    const { given, end } = afterCall(sql, found.index + found[0].length - 1);
    const { parameters, body } = functions.get(found[1] as string) as Call;
    const whole = body.replace(/\bedition\.(?=\w)/g, "(edition).");
    const arguments_ = given.map((value, index) => `${value} as ${parameters[index]}`).join(", ");
    return expand(
      `${sql.slice(0, found.index)}(select ${whole} from (select ${arguments_}) called)${sql.slice(end)}`
    );
  };
  return expand;
};
