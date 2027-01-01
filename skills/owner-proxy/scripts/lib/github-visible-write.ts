export interface GitHubVisibleWrite {
  source: "github";
  destination: string;
  hostname: string | undefined;
}

type GitHubApiOption = "switch" | "value" | "field" | "hostname" | "input" | "method";

const githubApiOptions: Readonly<Record<string, GitHubApiOption | undefined>> = {
  "--include": "switch",
  "-i": "switch",
  "--paginate": "switch",
  "--silent": "switch",
  "--slurp": "switch",
  "--verbose": "switch",
  "--cache": "value",
  "--jq": "value",
  "-q": "value",
  "--preview": "value",
  "-p": "value",
  "--template": "value",
  "-t": "value",
  "--field": "field",
  "-F": "field",
  "--raw-field": "field",
  "-f": "field",
  "--hostname": "hostname",
  "--input": "input",
  "--method": "method",
  "-X": "method",
};

export function githubVisibleWrite(
  cmd: readonly string[],
  inheritedHost: string | undefined
): GitHubVisibleWrite | undefined {
  const unsupported = () => new Error("Unsupported owner proxy GitHub command");
  if (cmd[1] !== "api") throw unsupported();
  let endpoint: string | undefined;
  let hostname: string | undefined;
  let method: string | undefined;
  let input = false;
  let afterOptions = false;
  const fields: { value: string; raw: boolean }[] = [];
  for (let index = 2; index < cmd.length; index++) {
    const argument = cmd[index] ?? "";
    if (!afterOptions && argument === "--") {
      afterOptions = true;
      continue;
    }
    if (afterOptions || !argument.startsWith("-") || argument === "-") {
      if (endpoint !== undefined) throw unsupported();
      endpoint = argument;
      continue;
    }
    const flag = argument.startsWith("--")
      ? (argument.split("=", 1)[0] ?? argument)
      : argument.slice(0, 2);
    const kind = githubApiOptions[flag];
    if (!kind) throw unsupported();
    if (kind === "switch") {
      if (argument !== flag && argument !== `${flag}=true` && argument !== `${flag}=false`)
        throw unsupported();
      continue;
    }
    const value = argument === flag ? cmd[++index] : argument.slice(flag.length).replace(/^=/, "");
    if (value === undefined) throw unsupported();
    switch (kind) {
      case "hostname":
        hostname = value;
        break;
      case "method":
        method = value.toUpperCase();
        break;
      case "input":
        input = true;
        break;
      case "field":
        fields.push({ value, raw: flag === "--raw-field" || flag === "-f" });
        break;
    }
  }
  const path = endpoint?.split("?", 1)[0]?.replace(/^\//, "");
  if (!path || path.startsWith("/") || /[\\:#\s]/.test(path)) throw unsupported();
  const hasBody = input || fields.length > 0;
  const verb = method ?? (hasBody ? "POST" : "GET");
  const read = verb === "GET" || verb === "HEAD";
  if (!read && !["POST", "PUT", "PATCH", "DELETE"].includes(verb)) throw unsupported();

  const normalizedPath = new URL(path, "https://github.invalid/").pathname.toLowerCase();
  if (normalizedPath === "/graphql" || normalizedPath === "/graphql/") {
    const queries = fields.filter(({ value }) => /^query(?:=|\[|$)/.test(value));
    const [field] = queries;
    const query =
      queries.length === 1 && field?.raw && field.value.startsWith("query=")
        ? field.value.slice("query=".length)
        : undefined;
    if (
      endpoint === "graphql" &&
      !input &&
      (read || verb === "POST") &&
      query !== undefined &&
      /^\s*(?:query\b|\{)/.test(query) &&
      !/\b(?:mutation|subscription)\b/.test(query)
    )
      return;
  } else if (read) {
    return;
  }

  const host = hostname ?? inheritedHost ?? "github.com";
  if (!/^[a-z\d.-]+(?::\d+)?$/i.test(host)) throw unsupported();
  return { source: "github", destination: `github://${host}/${path}`, hostname };
}
