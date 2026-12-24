import { createRequire } from "node:module";
import type * as TypeScript from "typescript";

const require = createRequire(import.meta.url);

export function javascriptCell(code: string): {
  ts: typeof TypeScript;
  source: TypeScript.SourceFile;
  literal: (node: TypeScript.Node | undefined) => string | undefined;
} {
  const ts: typeof TypeScript = require("typescript");
  const source = ts.createSourceFile(
    "eval-cell.js",
    code,
    ts.ScriptTarget.Latest,
    false,
    ts.ScriptKind.JS
  );
  const literal = (node: TypeScript.Node | undefined) =>
    node !== undefined && ts.isStringLiteralLike(node) ? node.text : undefined;
  return { ts, source, literal };
}

const PYTHON_CELL_HELPERS = `
import ast, json, sys

def literal(node):
    return node.value if isinstance(node, ast.Constant) and isinstance(node.value, str) else None

def getattr_arguments(node):
    if isinstance(node, ast.Call) and isinstance(node.func, ast.Name) and node.func.id == 'getattr' and len(node.args) >= 2:
        return node.args

def named(node):
    if isinstance(node, ast.Attribute):
        return node.attr
    if isinstance(node, ast.Subscript):
        return literal(node.slice)
    if isinstance(node, ast.Name):
        return node.id
    lookup = getattr_arguments(node)
    if lookup:
        return literal(lookup[1])

def dictionary(node):
    return fields((literal(key), value) for key, value in zip(node.keys, node.values)) if isinstance(node, ast.Dict) else {}

def arguments(call):
    if not call.args:
        return fields((keyword.arg, keyword.value) for keyword in call.keywords)
    if len(call.args) == 1 and not call.keywords:
        return dictionary(call.args[0])
    return {}
`;

export function pythonCell(script: string, code: string, what: string): unknown {
  const result = Bun.spawnSync(["python3", "-I", "-S", "-c", PYTHON_CELL_HELPERS + script], {
    stdin: Buffer.from(code),
    stdout: "pipe",
    stderr: "pipe",
  });
  if (result.exitCode !== 0)
    throw new Error(`python3 could not read a Python eval cell for ${what}: ${result.stderr}`);
  return JSON.parse(result.stdout.toString());
}
