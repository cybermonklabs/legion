import { readFileSync } from "node:fs";

type Call = (given: string[]) => string;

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
const madeBy = (migration: string): [string, Call][] =>
  [
    ...migration.matchAll(
      /create function public\.(\w+)\(([^)]*)\) returns [\w[\]]+\nlanguage sql (?:immutable|stable)[^\n]*\nreturn ([\s\S]*?);\n/g
    ),
  ].map(([, name = "", list = "", body = ""]) => {
    const parameters = list.split(",").map((one) => one.trim().split(" ")[0]);
    const whole = body.replace(/\bedition\.(?=\w)/g, "(edition).");
    return [
      name,
      (given) =>
        `(select ${whole} from (select ${given.map((value, index) => `${value} as ${parameters[index]}`).join(", ")}) called)`,
    ];
  });

/**
 * The lists of keys that run as the owner of the tables, so a read login may not run them. To a login that no row policy
 * holds they answer the select before their condition on the role of requests.
 */
const keysBy = (migration: string): [string, Call][] =>
  [
    ...migration.matchAll(
      /create function public\.(\w+_anchor_keys)\(document_ids uuid\[\]\)(?:(?!\$\$)[\s\S])*\$\$\n([\s\S]*?)\n +and \(not \(select public\.dispatch_request_role/g
    ),
  ].map(([, name = "", body = ""]) => [
    name,
    ([documents = ""]) => `(${body.replace("any(document_ids)", () => `any(${documents})`)})`,
  ]);

/**
 * The rule of who sees what a session wrote, which a read login may not run. A viewer who sees every project never gets to it,
 * but PostgreSQL refuses a statement that names it. A statement that does get to this stand-in divides by zero.
 */
const neverReached = ["content", "clause", "addressed"].map((part): [string, Call] => [
  `session_${part}_visible`,
  ([session]) => `(length(${session}) / 0 = 1)`,
]);

/** Gives a statement without the calls that the database lacks or that a read login may not run. */
export const expanded = (migrations: string[]) => {
  const calls = new Map(neverReached);
  for (const file of migrations) {
    const migration = readFileSync(file, "utf8");
    for (const [name, call] of [...madeBy(migration), ...keysBy(migration)]) calls.set(name, call);
  }
  const named = new RegExp(`(?:\\bpublic\\.)?\\b(${[...calls.keys()].join("|")})\\(`);
  const expand = (sql: string): string => {
    const found = named.exec(sql);
    if (!found) return sql;
    const { given, end } = afterCall(sql, found.index + found[0].length - 1);
    const call = calls.get(found[1] as string) as Call;
    return expand(`${sql.slice(0, found.index)}${call(given)}${sql.slice(end)}`);
  };
  return expand;
};
