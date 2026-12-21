/**
 * The mechanics the rig's readers of an eval cell share: design-completion-form.ts reads a cell's
 * calls of the `legion` tool, and controller-p0-envoy-intake.ts its Envoy messages. Each reads the
 * cell's syntax tree and never runs it, and each keeps its own rule for what it cannot read.
 */
import { createRequire } from "node:module";
import type * as TypeScript from "typescript";

const require = createRequire(import.meta.url);

/** `code`, a JavaScript eval cell, on TypeScript's syntax tree, with the text of a node that is a
 * string literal. */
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

// The definitions each Python reader's script starts with. `dictionary` and `arguments` call
// `fields`, which each script defines with its own rule for a key that no literal gives.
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

/**
 * The JSON that `script`, a Python reader of an eval cell, prints for `code`, the cell, read on
 * Python's own syntax tree and string escape rules. The script reads the cell on stdin and only
 * parses it: the isolated interpreter never imports from it, compiles it for execution or runs it.
 * A script that fails throws, naming `what` it reads and its error.
 */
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
