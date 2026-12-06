/** The operation a GraphQL request selects: by its document, `operationName` and variables, each
 * field with its response key, canonical name, bound arguments and nested selection. Historical
 * capture owns this parser, and the scored-run launcher's `gh` stand-in is to consume this same
 * implementation; no stand-in of this part imports it yet. Arguments and variables are kept for
 * provenance. This module does not project source data. */
export type Selection = {
  key: string;
  name: string;
  arguments?: Record<string, unknown>;
  fields?: Selection;
  types?: string[];
}[];
export type SelectedOperation = {
  kind: "query" | "mutation" | "subscription";
  name?: string;
  fields: Selection;
};

class Variable {
  constructor(readonly name: string) {}
}
type Input = string | number | boolean | null | Variable | Input[] | { [key: string]: Input };
type Directive = { name: string; arguments: Record<string, Input> };
type RawField = {
  kind: "field";
  key: string;
  name: string;
  arguments: Record<string, Input>;
  fields?: RawSelection;
  directives: Directive[];
};
type RawSelection = (
  | RawField
  | {
      kind: "fragment";
      name?: string;
      type?: string;
      fields?: RawSelection;
      directives: Directive[];
    }
)[];
type RawOperation = {
  kind: SelectedOperation["kind"];
  name?: string;
  defaults: Record<string, Input>;
  fields: RawSelection;
};
class InvalidGraphQL extends Error {}

function blockString(token: string) {
  const lines = token.slice(3, -3).replace(/\\"""/g, '"""').replace(/\r\n?/g, "\n").split("\n");
  let indent = Infinity;
  for (const line of lines.slice(1)) {
    if (line.trim()) indent = Math.min(indent, /^[ \t]*/.exec(line)?.[0].length ?? 0);
  }
  if (Number.isFinite(indent)) {
    for (let i = 1; i < lines.length; i++) lines[i] = (lines[i] ?? "").slice(indent);
  }
  while (lines.length && !lines[0]?.trim()) lines.shift();
  while (lines.length && !lines.at(-1)?.trim()) lines.pop();
  return lines.join("\n");
}

/** The requested operation, including bound arguments. Unsupported/malformed documents give no
 * operation; callers must not guess another operation or a variable's value. */
export function selectedOperation(
  source: string,
  variables: Readonly<Record<string, unknown>> = {},
  operationName?: string
): SelectedOperation | undefined {
  const tokens: string[] = [];
  const lexical =
    /(?:#[^\r\n]*|[\s,]+)|"""(?:\\"""|(?!""")[\s\S])*"""|"(?:\\.|[^"\\\r\n])*"|\.\.\.|-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?|[_A-Za-z][_0-9A-Za-z]*|[!$():=@[\]{|}&]/y;
  let offset = 0;
  while (offset < source.length) {
    lexical.lastIndex = offset;
    const token = lexical.exec(source)?.[0];
    if (!token) return undefined;
    offset = lexical.lastIndex;
    if (!/^[\s,#]/.test(token)) tokens.push(token);
  }
  let at = 0;
  const peek = () => tokens[at];
  const take = (expected?: string) => {
    const token = tokens[at++];
    if (token === undefined || (expected !== undefined && token !== expected))
      throw new InvalidGraphQL();
    return token;
  };
  const name = () => {
    const token = take();
    if (!/^[_A-Za-z][_0-9A-Za-z]*$/.test(token)) throw new InvalidGraphQL();
    return token;
  };
  const input = (): Input => {
    if (peek() === "$") {
      take("$");
      return new Variable(name());
    }
    if (peek() === "[") {
      take("[");
      const values: Input[] = [];
      while (peek() !== "]") values.push(input());
      take("]");
      return values;
    }
    if (peek() === "{") {
      take("{");
      const values: Record<string, Input> = Object.create(null);
      while (peek() !== "}") {
        const key = name();
        take(":");
        values[key] = input();
      }
      take("}");
      return values;
    }
    const token = take();
    if (token.startsWith('"""')) return blockString(token);
    if (token.startsWith('"')) return JSON.parse(token) as string;
    if (token === "true") return true;
    if (token === "false") return false;
    if (token === "null") return null;
    if (/^-?\d/.test(token)) return Number(token);
    if (/^[_A-Za-z][_0-9A-Za-z]*$/.test(token)) return token;
    throw new InvalidGraphQL();
  };
  const args = (): Record<string, Input> => {
    const values: Record<string, Input> = Object.create(null);
    if (peek() !== "(") return values;
    take("(");
    while (peek() !== ")") {
      const key = name();
      take(":");
      values[key] = input();
    }
    take(")");
    return values;
  };
  const directives = (): Directive[] => {
    const values: Directive[] = [];
    while (peek() === "@") {
      take("@");
      values.push({ name: name(), arguments: args() });
    }
    return values;
  };
  const selection = (): RawSelection => {
    take("{");
    const fields: RawSelection = [];
    while (peek() !== "}") {
      if (peek() === "...") {
        take("...");
        let type: string | undefined;
        let fragment: string | undefined;
        if (peek() === "on") {
          take("on");
          type = name();
        } else if (peek() !== "@" && peek() !== "{") fragment = name();
        const declared = directives();
        fields.push({
          kind: "fragment",
          name: fragment,
          type,
          directives: declared,
          ...(peek() === "{" && { fields: selection() }),
        });
      } else {
        const key = name();
        let fieldName = key;
        if (peek() === ":") {
          take(":");
          fieldName = name();
        }
        const arguments_ = args();
        const declared = directives();
        fields.push({
          kind: "field",
          key,
          name: fieldName,
          arguments: arguments_,
          directives: declared,
          ...(peek() === "{" && { fields: selection() }),
        });
      }
    }
    take("}");
    return fields;
  };
  const type = (): void => {
    if (peek() === "[") {
      take("[");
      type();
      take("]");
    } else name();
    if (peek() === "!") take("!");
  };
  try {
    const operations: RawOperation[] = [];
    const fragments = new Map<
      string,
      { type: string; fields: RawSelection; directives: Directive[] }
    >();
    while (at < tokens.length) {
      if (peek() === "fragment") {
        take("fragment");
        const id = name();
        take("on");
        const on = name();
        const declared = directives();
        fragments.set(id, { type: on, directives: declared, fields: selection() });
      } else {
        let kind: SelectedOperation["kind"] = "query";
        let id: string | undefined;
        const defaults: Record<string, Input> = Object.create(null);
        if (peek() !== "{") {
          const declared = take();
          if (declared !== "query" && declared !== "mutation" && declared !== "subscription")
            throw new InvalidGraphQL();
          kind = declared;
          if (peek() !== "(" && peek() !== "{" && peek() !== "@") id = name();
          if (peek() === "(") {
            take("(");
            while (peek() !== ")") {
              take("$");
              const variable = name();
              take(":");
              type();
              if (peek() === "=") {
                take("=");
                defaults[variable] = input();
              }
              if (directives().length) throw new InvalidGraphQL();
            }
            take(")");
          }
          if (directives().length) throw new InvalidGraphQL();
        }
        operations.push({ kind, name: id, defaults, fields: selection() });
      }
    }
    const operation = operationName
      ? operations.find((item) => item.name === operationName)
      : operations.length === 1
        ? operations[0]
        : undefined;
    if (!operation) return undefined;
    const environment: Record<string, unknown> = Object.create(null);
    const resolve = (value: Input): unknown => {
      if (value instanceof Variable) return environment[value.name];
      if (Array.isArray(value)) return value.map(resolve);
      if (value !== null && typeof value === "object")
        return Object.fromEntries(
          Object.entries(value).map(([key, child]) => [key, resolve(child)])
        );
      return value;
    };
    for (const [key, value] of Object.entries(operation.defaults))
      environment[key] = resolve(value);
    Object.assign(environment, variables);
    const included = (declared: readonly Directive[]) => {
      for (const directive of declared) {
        const value = resolve(directive.arguments.if ?? null);
        if (
          (directive.name !== "skip" && directive.name !== "include") ||
          typeof value !== "boolean"
        )
          throw new InvalidGraphQL();
        if ((directive.name === "skip" && value) || (directive.name === "include" && !value))
          return false;
      }
      return true;
    };
    const expand = (
      raw: RawSelection,
      types: string[] = [],
      active = new Set<string>()
    ): Selection => {
      const fields: Selection = [];
      for (const field of raw) {
        if (!included(field.directives)) continue;
        if (field.kind === "fragment") {
          if (field.name) {
            const fragment = fragments.get(field.name);
            if (!fragment || active.has(field.name)) throw new InvalidGraphQL();
            if (!included(fragment.directives)) continue;
            const next = new Set(active);
            next.add(field.name);
            fields.push(...expand(fragment.fields, [...types, fragment.type], next));
          } else if (field.fields)
            fields.push(
              ...expand(field.fields, field.type ? [...types, field.type] : types, active)
            );
          else throw new InvalidGraphQL();
        } else {
          const bound = Object.fromEntries(
            Object.entries(field.arguments)
              .map(([key, value]) => [key, resolve(value)])
              .filter(([, value]) => value !== undefined)
          );
          fields.push({
            key: field.key,
            name: field.name,
            ...(Object.keys(bound).length && { arguments: bound }),
            ...(types.length && { types }),
            ...(field.fields && { fields: expand(field.fields, [], active) }),
          });
        }
      }
      return fields;
    };
    return {
      kind: operation.kind,
      ...(operation.name && { name: operation.name }),
      fields: expand(operation.fields),
    };
  } catch (error) {
    if (!(error instanceof InvalidGraphQL) && !(error instanceof SyntaxError)) throw error;
    return undefined;
  }
}
