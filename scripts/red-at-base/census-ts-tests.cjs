// census-ts-tests.cjs is scripts/red-at-base/census.py's reader of Bun test files, and of the
// modules they import, at one revision of a git checkout. It reads the paths on stdin, one a line,
// takes each file's text at the revision (argv[2]) from git cat-file, and writes JSON to stdout:
// cases, each test(...) or it(...) case with a callback, by the name bun test's -t matches (each
// enclosing describe's name and its own, with a blank between them), its file and line, a hash of
// the tokens of its callback, comments and layout left out, together with the values a table or a
// loop gives that case, and the names its callback uses; and files, for each file its helpers
// (each top-level function, and each top-level const that holds one, with its hash and the names
// it uses) and each name it imports from a relative module.
//
// A name is expanded as bun names the case: test.each(table)(name, ...) formats name with each
// row (%s, %d, %i, %f, %j, %o, %p, %#, %%, and $key for a row that is an object), and a template
// name takes the values of the enclosing for (const ... of [...]) loops and [...].forEach callbacks
// over literal arrays. A name the helper cannot expand is written with name null and the reason.
//
// It reads the typescript package from CENSUS_TYPESCRIPT, a directory, or else from the
// node_modules of the current directory.
const { execFileSync } = require("node:child_process");
const crypto = require("node:crypto");
const path = require("node:path");

const revision = process.argv[2];
if (!revision) {
  console.error("usage: census-ts-tests.cjs <revision> (paths on stdin)");
  process.exit(2);
}

let ts;
try {
  ts = require(
    process.env.CENSUS_TYPESCRIPT || require.resolve("typescript", { paths: [process.cwd()] })
  );
} catch (error) {
  console.error(
    `census-ts-tests: no typescript package (${error.message}); run bun install at the checkout's root, or set CENSUS_TYPESCRIPT to a typescript package directory`
  );
  process.exit(2);
}

const UNKNOWN = Symbol("unknown");

class Unresolved extends Error {}

// value: the constant a literal expression holds, or UNKNOWN.
function value(node, env) {
  if (
    ts.isParenthesizedExpression(node) ||
    ts.isAsExpression(node) ||
    ts.isSatisfiesExpression?.(node)
  ) {
    return value(node.expression, env);
  }
  if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) return node.text;
  if (ts.isNumericLiteral(node)) return Number(node.text);
  if (ts.isPrefixUnaryExpression(node) && node.operator === ts.SyntaxKind.MinusToken) {
    const inner = value(node.operand, env);
    return typeof inner === "number" ? -inner : UNKNOWN;
  }
  if (node.kind === ts.SyntaxKind.TrueKeyword) return true;
  if (node.kind === ts.SyntaxKind.FalseKeyword) return false;
  if (node.kind === ts.SyntaxKind.NullKeyword) return null;
  if (ts.isIdentifier(node)) {
    if (node.text === "undefined") return undefined;
    return Object.hasOwn(env, node.text) ? env[node.text] : UNKNOWN;
  }
  if (ts.isTemplateExpression(node)) {
    let text = node.head.text;
    for (const span of node.templateSpans) {
      const part = value(span.expression, env);
      if (part === UNKNOWN) return UNKNOWN;
      text += String(part) + span.literal.text;
    }
    return text;
  }
  if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.PlusToken) {
    const left = value(node.left, env);
    const right = value(node.right, env);
    return left === UNKNOWN || right === UNKNOWN ? UNKNOWN : left + right;
  }
  if (ts.isPropertyAccessExpression(node)) {
    const object = value(node.expression, env);
    return object !== null && typeof object === "object" && Object.hasOwn(object, node.name.text)
      ? object[node.name.text]
      : UNKNOWN;
  }
  if (ts.isArrayLiteralExpression(node)) {
    const items = [];
    for (const element of node.elements) {
      const item = value(element, env);
      if (item === UNKNOWN) return UNKNOWN;
      items.push(item);
    }
    return items;
  }
  if (ts.isObjectLiteralExpression(node)) {
    const object = {};
    for (const property of node.properties) {
      if (
        !ts.isPropertyAssignment(property) ||
        !(ts.isIdentifier(property.name) || ts.isStringLiteral(property.name))
      ) {
        return UNKNOWN;
      }
      const item = value(property.initializer, env);
      if (item === UNKNOWN) return UNKNOWN;
      object[property.name.text] = item;
    }
    return object;
  }
  return UNKNOWN;
}

// bind: the names a binding (an identifier, or an array or object pattern) takes from a value.
function bind(binding, item, into) {
  if (ts.isIdentifier(binding)) {
    into[binding.text] = item;
    return;
  }
  if (ts.isArrayBindingPattern(binding)) {
    binding.elements.forEach((element, i) => {
      if (ts.isOmittedExpression(element)) return;
      bind(element.name, Array.isArray(item) ? item[i] : UNKNOWN, into);
    });
    return;
  }
  if (ts.isObjectBindingPattern(binding)) {
    for (const element of binding.elements) {
      const key = (element.propertyName ?? element.name).getText();
      bind(element.name, item !== null && typeof item === "object" ? item[key] : UNKNOWN, into);
    }
  }
}

// format: bun's name for one row of test.each.
function format(template, args, index) {
  const row =
    args.length === 1 && args[0] !== null && typeof args[0] === "object" && !Array.isArray(args[0])
      ? args[0]
      : null;
  if (row && /\$[A-Za-z_]/.test(template)) {
    return template.replace(
      /\$([A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*)/g,
      (_, key) => {
        let item = row;
        for (const part of key.split(".")) item = item?.[part];
        return String(item);
      }
    );
  }
  let next = 0;
  return template.replace(/%[sdifjoOp#%]/g, (directive) => {
    if (directive === "%%") return "%";
    if (directive === "%#") return String(index);
    if (next >= args.length) return directive;
    const item = args[next++];
    switch (directive) {
      case "%s":
        return typeof item === "string" ? item : (JSON.stringify(item) ?? String(item));
      case "%d":
      case "%i":
        return String(Math.trunc(Number(item)));
      case "%f":
        return String(Number(item));
      default:
        return JSON.stringify(item);
    }
  });
}

// callee: "test", "describe" or "" for the function a call calls, through .each, .skip, .only,
// .if(...) and the like, and through an object that holds it (host.describe).
function callee(expression) {
  if (ts.isIdentifier(expression))
    return ["test", "it", "describe"].includes(expression.text)
      ? expression.text === "describe"
        ? "describe"
        : "test"
      : "";
  if (ts.isPropertyAccessExpression(expression)) {
    const name = expression.name.text;
    if (name === "describe") return "describe";
    if (name === "test" || name === "it") return "test";
    return callee(expression.expression);
  }
  if (ts.isCallExpression(expression)) return callee(expression.expression);
  return "";
}

// table: the rows of the .each call a callee goes through, or null where it goes through none.
function table(expression, env) {
  if (ts.isCallExpression(expression)) {
    const inner = expression.expression;
    if (ts.isPropertyAccessExpression(inner) && inner.name.text === "each") {
      const rows =
        expression.arguments.length === 1 ? value(expression.arguments[0], env) : UNKNOWN;
      if (!Array.isArray(rows))
        throw new Unresolved(
          `its table is no literal array: ${expression.arguments[0]?.getText() ?? "none"}`
        );
      return rows;
    }
    return table(inner, env);
  }
  if (ts.isPropertyAccessExpression(expression)) return table(expression.expression, env);
  return null;
}

function isFunction(node) {
  return node && (ts.isArrowFunction(node) || ts.isFunctionExpression(node));
}

// tokens: the text of each token of a node, comments and layout left out.
function tokens(node, file, into) {
  const children = node.getChildren(file);
  if (children.length === 0) {
    if (node.kind !== ts.SyntaxKind.EndOfFileToken) into.push(node.getText(file));
    return into;
  }
  for (const child of children) {
    if (child.kind >= ts.SyntaxKind.FirstJSDocNode && child.kind <= ts.SyntaxKind.LastJSDocNode)
      continue;
    tokens(child, file, into);
  }
  return into;
}

// names: each identifier a node uses, but a property name after a dot, sorted, once each.
function names(node) {
  const into = new Set();
  const walk = (child) => {
    if (ts.isPropertyAccessExpression(child)) {
      walk(child.expression);
      return;
    }
    if (ts.isIdentifier(child)) {
      into.add(child.text);
      return;
    }
    ts.forEachChild(child, walk);
  };
  walk(node);
  return [...into].sort();
}

function census(name, text) {
  const extension = path.extname(name);
  const kind =
    {
      ".tsx": ts.ScriptKind.TSX,
      ".jsx": ts.ScriptKind.JSX,
      ".js": ts.ScriptKind.JS,
      ".mjs": ts.ScriptKind.JS,
      ".cjs": ts.ScriptKind.JS,
    }[extension] ?? ts.ScriptKind.TS;
  const file = ts.createSourceFile(name, text, ts.ScriptTarget.Latest, true, kind);
  if (file.parseDiagnostics.length) {
    throw new Error(`${name} at ${revision}: ${file.parseDiagnostics.length} parse errors`);
  }
  const found = [];
  const line = (node) => file.getLineAndCharacterOfPosition(node.getStart(file)).line + 1;

  // A scope holds env, every value a name holds (each const of a literal value, and each binding
  // of a loop or a table), and bound, the bindings of loops and tables alone: a case's inputs,
  // which its hash takes with its callback.
  const enter = (scope, binding, item) => {
    const inner = { env: { ...scope.env }, bound: { ...scope.bound } };
    const names = {};
    bind(binding, item, names);
    Object.assign(inner.env, names);
    Object.assign(inner.bound, names);
    return inner;
  };

  // cases: each name a call gives, with the scope of its callback: one for a plain call, one for
  // each row of a table.
  function cases(call, scope) {
    const label = call.arguments[0];
    const rows = table(call.expression, scope.env);
    const callback = call.arguments.find(isFunction);
    const out = [];
    for (const [index, row] of (rows ?? [null]).entries()) {
      const args = rows === null ? [] : Array.isArray(row) ? row : [row];
      let inner = { env: { ...scope.env }, bound: { ...scope.bound } };
      if (rows !== null && callback) {
        callback.parameters.forEach((parameter, i) => {
          inner = enter(inner, parameter.name, args[i]);
        });
      }
      let name = label ? value(label, scope.env) : UNKNOWN;
      if (typeof name !== "string")
        throw new Unresolved(`its name is no literal: ${label?.getText(file) ?? "none"}`);
      if (rows !== null) name = format(name, args, index);
      out.push({ name, inner, row: rows === null ? null : args });
    }
    return out;
  }

  function visit(node, prefix, scope) {
    if (ts.isVariableStatement(node) && node.declarationList.flags & ts.NodeFlags.Const) {
      for (const declaration of node.declarationList.declarations) {
        if (!ts.isIdentifier(declaration.name) || !declaration.initializer) continue;
        const held = value(declaration.initializer, scope.env);
        if (held !== UNKNOWN) scope.env[declaration.name.text] = held;
      }
    }
    if (
      ts.isForOfStatement(node) &&
      ts.isVariableDeclarationList(node.initializer) &&
      node.initializer.declarations.length === 1
    ) {
      const items = value(node.expression, scope.env);
      if (Array.isArray(items)) {
        for (const item of items) {
          visit(node.statement, prefix, enter(scope, node.initializer.declarations[0].name, item));
        }
        return;
      }
    }
    if (
      ts.isCallExpression(node) &&
      ts.isPropertyAccessExpression(node.expression) &&
      node.expression.name.text === "forEach" &&
      isFunction(node.arguments[0])
    ) {
      const items = value(node.expression.expression, scope.env);
      if (Array.isArray(items)) {
        const callback = node.arguments[0];
        items.forEach((item, index) => {
          let inner = scope;
          if (callback.parameters[0]) inner = enter(inner, callback.parameters[0].name, item);
          if (callback.parameters[1]) inner = enter(inner, callback.parameters[1].name, index);
          visit(callback.body, prefix, inner);
        });
        return;
      }
    }
    if (ts.isCallExpression(node)) {
      const what = callee(node.expression);
      const callback = node.arguments.find(isFunction);
      if (what && callback) {
        // hashOf: the case's tokens and its inputs, the row of its table and the bindings of the
        // loops around it.
        const hashOf = (row) => {
          const hash = crypto.createHash("sha256");
          hash.update(tokens(callback, file, []).join("\n"));
          hash.update(
            `\n${JSON.stringify([row, scope.bound], (_, v) => (v === undefined ? null : v))}`
          );
          return hash.digest("hex");
        };
        let named;
        try {
          named = cases(node, scope);
        } catch (error) {
          if (!(error instanceof Unresolved)) throw error;
          // A case the helper cannot name is still compared by the text of its name and its hash,
          // so that one the diff leaves alike is not reported.
          found.push({
            file: name,
            name: null,
            template: [...prefix, node.arguments[0]?.getText(file) ?? ""].join(" "),
            line: line(node),
            hash: hashOf(null),
            refs: names(callback),
            why: `${what} at line ${line(node)}: ${error.message}`,
          });
          return;
        }
        for (const { name: own, inner, row } of named) {
          const full = [...prefix, own];
          if (what === "describe") {
            visit(callback.body, full, inner);
            continue;
          }
          found.push({
            file: name,
            name: full.join(" "),
            line: line(node),
            hash: hashOf(row),
            refs: names(callback),
          });
        }
        return;
      }
    }
    ts.forEachChild(node, (child) => visit(child, prefix, scope));
  }

  visit(file, [], { env: {}, bound: {} });

  const helpers = {};
  const imports = {};
  const helper = (helperName, node) => {
    const hash = crypto.createHash("sha256");
    hash.update(tokens(node, file, []).join("\n"));
    helpers[helperName] = { hash: hash.digest("hex"), refs: names(node) };
  };
  for (const statement of file.statements) {
    if (ts.isFunctionDeclaration(statement) && statement.name && statement.body) {
      helper(statement.name.text, statement);
    } else if (ts.isVariableStatement(statement)) {
      for (const declaration of statement.declarationList.declarations) {
        if (ts.isIdentifier(declaration.name) && isFunction(declaration.initializer)) {
          helper(declaration.name.text, declaration.initializer);
        }
      }
    } else if (
      ts.isImportDeclaration(statement) &&
      ts.isStringLiteral(statement.moduleSpecifier) &&
      statement.moduleSpecifier.text.startsWith(".") &&
      statement.importClause
    ) {
      const spec = statement.moduleSpecifier.text;
      const clause = statement.importClause;
      if (clause.name) imports[clause.name.text] = { spec, name: "default" };
      if (clause.namedBindings && ts.isNamedImports(clause.namedBindings)) {
        for (const element of clause.namedBindings.elements) {
          imports[element.name.text] = { spec, name: (element.propertyName ?? element.name).text };
        }
      }
    }
  }
  return { cases: found, helpers, imports };
}

const paths = require("node:fs")
  .readFileSync(0, "utf8")
  .split("\n")
  .map((line) => line.trim())
  .filter(Boolean);
const result = { cases: [], files: {} };
for (const name of paths) {
  const text = execFileSync("git", ["show", `${revision}:${name}`], {
    encoding: "utf8",
    maxBuffer: 256 * 1024 * 1024,
  });
  const { cases, helpers, imports } = census(name, text);
  result.cases.push(...cases);
  result.files[name] = { helpers, imports };
}
process.stdout.write(`${JSON.stringify(result, null, 1)}\n`);
