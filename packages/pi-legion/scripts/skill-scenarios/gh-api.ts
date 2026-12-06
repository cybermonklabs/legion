type Field = { key: string; value?: string; source?: string };
type Request = {
  endpoint: string;
  method: string;
  fields: Field[];
  params: ParamMap;
  input?: string;
  /** `--paginate`, `--slurp` and the optional `--jq` filter, as gh reads its flags. */
  paginate: boolean;
  slurp: boolean;
  jq?: string;
};

const valueFlag =
  /^(--(?:method|input|field|raw-field|header|hostname|cache|jq|preview|template)(?==|$)|-[XfFHqpt])/;
const switchFlag =
  /^(?:-[i]+|--(?:include|paginate|slurp|silent|verbose|allow-escape-sequences)(?:=(?:true|false))?)$/;

/** Read an argv starting with `api`, before resolving any file or stdin sources. */
export function parseGhApi(argv: readonly string[]): Request | { error: string } {
  let endpoint: string | undefined;
  let method: string | undefined;
  let input: string | undefined;
  let paginate = false;
  let slurp = false;
  let jq: string | undefined;
  let template = "";
  let silent = false;
  let verbose = false;
  let flags = true;
  const fields: Field[] = [];
  const rawFields: Field[] = [];
  const magicFields: Field[] = [];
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
    if (switchFlag.test(arg)) {
      if (arg.startsWith("--paginate")) paginate = !arg.endsWith("=false");
      if (arg.startsWith("--slurp")) slurp = !arg.endsWith("=false");
      if (arg.startsWith("--silent")) silent = !arg.endsWith("=false");
      if (arg.startsWith("--verbose")) verbose = !arg.endsWith("=false");
      continue;
    }
    const flag = valueFlag.exec(arg)?.[0];
    if (flag === undefined) return { error: `unknown flag: ${arg}` };
    const suffix = arg.slice(flag.length);
    const value = suffix === "" ? argv[++index] : suffix.replace(/^=/, "");
    if (value === undefined) return { error: `flag needs an argument: ${flag}` };
    if (flag === "-X" || flag === "--method") method = value.toUpperCase();
    else if (flag === "--input") input = value || undefined;
    else if (flag === "-q" || flag === "--jq") jq = value || undefined;
    else if (flag === "-t" || flag === "--template") template = value;
    else if (flag === "-f" || flag === "--raw-field" || flag === "-F" || flag === "--field") {
      const separator = value.indexOf("=");
      const key = separator < 0 ? value : value.slice(0, separator);
      const text = separator < 0 ? undefined : value.slice(separator + 1);
      const magic = flag === "-F" || flag === "--field";
      const source = magic && text?.startsWith("@") ? text.slice(1) : undefined;
      const field = { key, value: text, source };
      fields.push(field);
      (magic ? magicFields : rawFields).push(field);
    }
  }
  if (!endpoint) return { error: "gh api requires exactly one endpoint" };
  // gh checks the flag values before inferring POST from fields or input.
  if (paginate && (method ?? "GET") !== "GET" && endpoint !== "graphql")
    return { error: "the `--paginate` option is not supported for non-GET requests" };
  if (paginate && input !== undefined)
    return { error: "the `--paginate` option is not supported with `--input`" };
  if (slurp && (jq !== undefined || template !== ""))
    return { error: "the `--slurp` option is not supported with `--jq` or `--template`" };
  if (slurp && !paginate) return { error: "`--paginate` required when passing `--slurp`" };
  if (Number(template !== "") + Number(jq !== undefined) + Number(silent) + Number(verbose) > 1)
    return { error: "only one of `--template`, `--jq`, `--silent`, or `--verbose` may be used" };

  // gh builds one tree from raw fields first, regardless of their position in argv.
  const params: ParamMap = new Map();
  for (const field of rawFields) {
    const error = addField(params, field, false);
    if (error !== undefined) return { error };
  }
  for (const field of magicFields) {
    const error = addField(params, field, true);
    if (error !== undefined) return { error };
  }
  return {
    endpoint,
    method: method ?? (input !== undefined || fields.length ? "POST" : "GET"),
    fields,
    params,
    input,
    paginate,
    slurp,
    jq,
  };
}

type Param = string | number | boolean | null | { source: string } | ParamMap | Param[];
type ParamMap = Map<string, Param>;

function paramType(value: Param): string {
  if (value === null) return "<nil>";
  if (value instanceof Map) return "map[string]interface {}";
  if (Array.isArray(value)) return "[]interface {}";
  if (typeof value === "number") return "int";
  if (typeof value === "boolean") return "bool";
  return "string";
}

function scalarValue(text: string | undefined, magic: boolean): Param {
  if (text === undefined || (magic && text === "null")) return null;
  if (magic) {
    if (text === "true" || text === "false") return text === "true";
    if (/^[+-]?[0-9]+$/.test(text)) {
      // strconv.Atoi on 64-bit gh accepts signed decimal integers in this range.
      const magnitude = text.replace(/^[+-]?0*/, "");
      const limit = text.startsWith("-") ? "9223372036854775808" : "9223372036854775807";
      if (
        magnitude.length < limit.length ||
        (magnitude.length === limit.length && magnitude <= limit)
      )
        return Number(text);
    }
  }
  return text;
}

/** Recover the nested body from a recorded call. Files are the captured bytes, not live paths. */
export function ghFieldBody(
  request: Request,
  files?: Record<string, string>
): Record<string, unknown> | undefined {
  let missing = false;
  function object(params: ParamMap): Record<string, unknown> {
    return Object.fromEntries(Array.from(params, ([key, value]) => [key, read(value)]));
  }
  function read(value: Param): unknown {
    if (value === null || typeof value !== "object") return value;
    if (value instanceof Map) return object(value);
    if (Array.isArray(value)) return value.map(read);
    const content = files?.[value.source];
    missing ||= content === undefined;
    return content;
  }
  const body = object(request.params);
  return missing ? undefined : body;
}

/** Apply gh v2.98.0's fields.go tree rules to a field without resolving its value. */
function addField(
  params: ParamMap,
  { key, value: text, source }: Field,
  magic: boolean
): string | undefined {
  const parts: string[] = [];
  let start = 0;
  for (let i = 0; i < key.length; i += 1) {
    if (key[i] === "[") {
      if (start === 0) parts.push(key.slice(0, i));
      start = i + 1;
    } else if (key[i] === "]") {
      parts.push(key.slice(start, i));
    }
  }
  if (start === 0 && text !== undefined) parts.push(key);
  if (parts.length === 0) {
    const field = text === undefined ? key : `${key}=${text}`;
    return `invalid key: ${JSON.stringify(field)}`;
  }
  if (text === undefined && parts.at(-1) !== "")
    return `field ${JSON.stringify(key)} requires a value separated by an '=' sign`;

  let dest = params;
  let array = false;
  let subkey = "";
  for (const part of parts) {
    if (part === "") {
      array = true;
      continue;
    }
    if (subkey !== "") {
      const existing = dest.get(subkey);
      if (array) {
        if (existing !== undefined && !Array.isArray(existing))
          return `expected array type under ${JSON.stringify(subkey)}, got ${paramType(existing)}`;
        const items = existing ?? [];
        const last = items.at(-1);
        const next = last instanceof Map ? last.get(part) : undefined;
        if (next === null) return `unexpected nil field under ${JSON.stringify(part)}`;
        if (last instanceof Map && (next === undefined || Array.isArray(next))) {
          dest = last;
        } else {
          const child: ParamMap = new Map();
          items.push(child);
          if (existing === undefined) dest.set(subkey, items);
          dest = child;
        }
        array = false;
      } else if (existing instanceof Map) {
        dest = existing;
      } else if (existing === undefined) {
        const child: ParamMap = new Map();
        dest.set(subkey, child);
        dest = child;
      } else {
        return `expected map type under ${JSON.stringify(subkey)}, got ${paramType(existing)}`;
      }
    }
    subkey = part;
  }

  const value = source === undefined ? scalarValue(text, magic) : { source };
  const existing = dest.get(subkey);
  if (array) {
    if (value === null) dest.set(subkey, []);
    else if (existing === undefined) dest.set(subkey, [value]);
    else if (Array.isArray(existing)) existing.push(value);
    else return `expected array type under ${JSON.stringify(subkey)}, got ${paramType(existing)}`;
  } else {
    if (existing !== undefined)
      return `unexpected override existing field under ${JSON.stringify(subkey)}`;
    dest.set(subkey, value);
  }
}
