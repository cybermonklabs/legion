import { readdirSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";

interface Operation {
  method: string;
  route: string;
}

const checkout = resolve(import.meta.dir, "../..");
const openAPIV1Paths = "packages/contracts/schemas/dispatch-openapi/paths";
const openAPIV2Paths = "packages/contracts/schemas/dispatch-openapi-v2/paths";
const brokerTable = "packages/envoy/internal/cipher/api/routes_table.go";
const httpMethods: Readonly<Record<string, true>> = {
  CONNECT: true,
  DELETE: true,
  GET: true,
  HEAD: true,
  OPTIONS: true,
  PATCH: true,
  POST: true,
  PUT: true,
  TRACE: true,
};
const pathItemMetadata: Readonly<Record<string, true>> = {
  description: true,
  parameters: true,
  servers: true,
  summary: true,
};

function operation(method: string, route: string, file: string): Operation {
  if (!route.startsWith("/") || /[\s?#]/.test(route)) {
    throw new Error(`Invalid route template ${JSON.stringify(route)} in ${file}`);
  }
  return { method, route };
}

function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function readPathItem(name: string, directory: string): Operation[] {
  const file = join(directory, name);
  if (!name.endsWith(".json")) throw new Error(`Unexpected OpenAPI path entry ${file}`);
  let route: string;
  let item: unknown;
  try {
    route = decodeURIComponent(name.slice(0, -5));
    item = JSON.parse(readFileSync(file, "utf8"));
  } catch (cause) {
    throw new Error(`Cannot read OpenAPI path item ${file}`, { cause });
  }
  if (!isObject(item)) throw new Error(`Expected an OpenAPI path item object in ${file}`);

  const operations: Operation[] = [];
  for (const [key, value] of Object.entries(item)) {
    if (Object.hasOwn(pathItemMetadata, key) || key.startsWith("x-")) continue;
    const method = key.toUpperCase();
    if (key !== key.toLowerCase() || !Object.hasOwn(httpMethods, method) || !isObject(value)) {
      throw new Error(`Invalid OpenAPI operation ${JSON.stringify(key)} in ${file}`);
    }
    operations.push(operation(method, route, file));
  }
  if (operations.length === 0) throw new Error(`No OpenAPI operations in ${file}`);
  return operations;
}

function readOpenAPI(directory: string, optional = false): Operation[] {
  const path = join(checkout, directory);
  let entries: string[];
  try {
    entries = readdirSync(path).sort();
  } catch (error) {
    if (optional && error instanceof Error && Reflect.get(error, "code") === "ENOENT") return [];
    throw error;
  }
  if (!optional && entries.length === 0) throw new Error(`No OpenAPI path items in ${path}`);
  return entries.flatMap((name) => readPathItem(name, path));
}

const goToken =
  /\/\/[^\n]*|\/\*[\s\S]*?\*\/|"(?:\\.|[^"\\])*"|`[^`]*`|'(?:\\.|[^'\\])*'|[A-Za-z_]\w*|\S/g;
const goClosingTokens: Readonly<Record<string, string>> = {
  "(": ")",
  "[": "]",
  "{": "}",
};

function readGoTokens(file: string): string[] {
  const tokens = readFileSync(file, "utf8").match(goToken) ?? [];
  return tokens.filter((token) => !token.startsWith("//") && !token.startsWith("/*"));
}

function goFields(tokens: string[], start: number, file: string): string[][] {
  const opening = tokens[start];
  if (!Object.hasOwn(goClosingTokens, opening)) {
    throw new Error(`Expected a Go argument or initializer list in ${file}`);
  }

  const closers = [goClosingTokens[opening]];
  const fields: string[][] = [];
  let fieldStart = start + 1;
  for (let i = fieldStart; i < tokens.length; i++) {
    const token = tokens[i];
    if (token === closers.at(-1)) {
      closers.pop();
      if (closers.length === 0) {
        if (i > fieldStart) fields.push(tokens.slice(fieldStart, i));
        return fields;
      }
    } else if (token === "," && closers.length === 1) {
      if (i === fieldStart) throw new Error(`Empty Go declaration field in ${file}`);
      fields.push(tokens.slice(fieldStart, i));
      fieldStart = i + 1;
    } else {
      if (Object.hasOwn(goClosingTokens, token)) closers.push(goClosingTokens[token]);
      if (token === ")" || token === "]" || token === "}") {
        throw new Error(`Unexpected Go closing token ${token} in ${file}`);
      }
    }
  }
  throw new Error(`Unclosed Go declaration list in ${file}`);
}

function goString(tokens: string[], file: string): string {
  const token = tokens[0];
  if (tokens.length === 1 && token.startsWith("`")) {
    return token.slice(1, -1).replaceAll("\r", "");
  }
  if (tokens.length === 1 && token.startsWith('"')) {
    try {
      return JSON.parse(token);
    } catch (cause) {
      throw new Error(`Unsupported Go string literal in ${file}`, { cause });
    }
  }
  throw new Error(`Expected a Go string literal in ${file}`);
}

function goPath(tokens: string[], file: string, constants: ReadonlyMap<string, string>): string {
  if (tokens.length % 2 !== 1 || tokens.some((token, i) => i % 2 === 1 && token !== "+")) {
    throw new Error(`Expected a Go route string or concatenation in ${file}`);
  }
  return tokens
    .filter((_, i) => i % 2 === 0)
    .map((token) => constants.get(token) ?? goString([token], file))
    .join("");
}

function goOperation(
  methodTokens: string[],
  routeTokens: string[],
  file: string,
  constants: ReadonlyMap<string, string>
): Operation {
  const constant = /^http\.Method([A-Z][a-z]+)$/.exec(methodTokens.join(""));
  const method = constant ? constant[1].toUpperCase() : goString(methodTokens, file);
  if (method && !Object.hasOwn(httpMethods, method)) {
    throw new Error(`Invalid HTTP method ${JSON.stringify(method)} in ${file}`);
  }
  return operation(method || "ANY", goPath(routeTokens, file, constants), file);
}

function readDispatchMounts(): Operation[] {
  const file =
    process.env.OWNER_PROXY_CHECKS_MOUNTED_PATHS ??
    join(checkout, "scripts/owner-proxy-checks", "dispatch-mounted-paths.json");
  let mounts: unknown;
  try {
    mounts = JSON.parse(readFileSync(file, "utf8"));
  } catch (cause) {
    throw new Error(`Cannot read Dispatch mounted-paths output from ${file}`, { cause });
  }
  const paths = isObject(mounts) ? mounts.paths : undefined;
  if (!Array.isArray(paths) || paths.length === 0) {
    throw new Error(`No Dispatch mounts in ${file}`);
  }
  return paths.map((row, i) => {
    if (
      !isObject(row) ||
      (row.method !== null && typeof row.method !== "string") ||
      typeof row.pattern !== "string" ||
      (row.method !== null && row.method !== "" && !Object.hasOwn(httpMethods, row.method))
    ) {
      throw new Error(`Invalid Dispatch mount ${i + 1} in ${file}`);
    }
    return operation(row.method || "ANY", row.pattern, file);
  });
}

function readBrokerRoutes(): Operation[] {
  const file = join(checkout, brokerTable);
  const tokens = readGoTokens(file);
  const tableStart = "func routes ( ) [ ] apiRoute { return [ ] apiRoute {".split(" ");
  const start = tokens.findIndex(
    (token, i) => token === "func" && tableStart.every((part, j) => tokens[i + j] === part)
  );
  if (start === -1) throw new Error(`Cannot find the broker routes() table in ${file}`);

  const rows = goFields(tokens, start + tableStart.length - 1, file);
  if (rows.length === 0) throw new Error(`No broker routes in ${file}`);
  const routes = rows.map((row, i) => {
    const location = `${file} route row ${i + 1}`;
    const fields = goFields(row, 0, location);
    if (row[0] !== "{" || row.at(-1) !== "}" || fields.length !== 3) {
      throw new Error(`Unexpected broker route initializer in ${location}`);
    }
    return { method: fields[0], path: fields[1], location };
  });

  const constants = new Map<string, string>();
  if (routes.some(({ path }) => path.includes("natsEndsRoute"))) {
    const definitions = join(checkout, "packages/envoy/internal/cipher/api/handlers_nats_ends.go");
    const declaration = /^const natsEndsRoute[ \t]*=[ \t]*(.+)$/m.exec(
      readFileSync(definitions, "utf8")
    );
    if (!declaration) throw new Error(`No natsEndsRoute declaration in ${definitions}`);
    constants.set("natsEndsRoute", goString(declaration[1].match(goToken) ?? [], definitions));
  }
  return routes.map(({ method, path, location }) => goOperation(method, path, location, constants));
}

export function declaredOperations(service: "dispatch" | "broker"): readonly Operation[] {
  if (service === "broker") return readBrokerRoutes();
  const operations = [
    ...readOpenAPI(openAPIV1Paths, true),
    ...readOpenAPI(openAPIV2Paths),
    ...readDispatchMounts(),
  ];
  return [
    ...new Map(operations.map((entry) => [`${entry.method} ${entry.route}`, entry])).values(),
  ];
}
