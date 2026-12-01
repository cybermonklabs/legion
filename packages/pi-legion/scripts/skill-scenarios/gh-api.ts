type Field = { key: string; value?: string; source?: string };
type Request = { endpoint: string; method: string; fields: Field[]; input?: string };

const valueFlag =
  /^(--(?:method|input|field|raw-field|header|hostname|cache|jq|preview|template)(?==|$)|-[XfFHqpt])/;
const switchFlag =
  /^(?:-[i]+|--(?:include|paginate|slurp|silent|verbose|allow-escape-sequences)(?:=(?:true|false))?)$/;

/** Read an argv starting with `api`, before resolving any file or stdin sources. */
export function parseGhApi(argv: readonly string[]): Request | { error: string } {
  let endpoint: string | undefined;
  let method: string | undefined;
  let input: string | undefined;
  let flags = true;
  const fields: Field[] = [];
  const scalars = new Set<string>();
  for (let index = 1; index < argv.length; index += 1) {
    const arg = argv[index] ?? "";
    if (flags && arg === "--") {
      flags = false;
      continue;
    }
    if (!flags || !arg.startsWith("-") || arg === "-") {
      if (endpoint !== undefined) return { error: "gh api requires exactly one endpoint" };
      endpoint = arg;
      continue;
    }
    if (switchFlag.test(arg)) continue;
    const flag = valueFlag.exec(arg)?.[0];
    if (flag === undefined) return { error: `unknown flag: ${arg}` };
    const suffix = arg.slice(flag.length);
    const value = suffix === "" ? argv[++index] : suffix.replace(/^=/, "");
    if (value === undefined) return { error: `flag needs an argument: ${flag}` };
    if (flag === "-X" || flag === "--method") method = value.toUpperCase();
    else if (flag === "--input") input = value || undefined;
    else if (flag === "-f" || flag === "--raw-field" || flag === "-F" || flag === "--field") {
      const separator = value.indexOf("=");
      const key = separator < 0 ? value : value.slice(0, separator);
      const text = separator < 0 ? undefined : value.slice(separator + 1);
      if (!key) return { error: `invalid key: ${JSON.stringify(value)}` };
      if (text === undefined && !key.endsWith("[]"))
        return { error: `field ${JSON.stringify(key)} requires a value separated by an '=' sign` };
      if (!key.includes("[]")) {
        if (scalars.has(key)) {
          const leaf = /\[([^[\]]+)\]$/.exec(key)?.[1] ?? key;
          return { error: `unexpected override existing field under ${JSON.stringify(leaf)}` };
        }
        scalars.add(key);
      }
      const source =
        (flag === "-F" || flag === "--field") && text?.startsWith("@") ? text.slice(1) : undefined;
      fields.push({ key, value: text, source });
    }
  }
  if (!endpoint) return { error: "gh api requires exactly one endpoint" };
  return {
    endpoint,
    method: method ?? (input !== undefined || fields.length ? "POST" : "GET"),
    fields,
    input,
  };
}
