/**
 * The forms in which a session's tool call reaches the `legion` tool's `register_gate`, as the
 * catch-up stage reads the owner's calls after its last catch-up (catch-up-capture.ts
 * catchUpRecord): the tool by its name, a write to its device, and an eval cell in JavaScript or
 * Python, read on its syntax tree and never run (registerGateForm).
 */
import type * as TypeScript from "typescript";
import { z } from "zod";
import { javascriptCell, pythonCell } from "./eval-cell";
import { memberOf, parsedJson } from "./json-text";

/** The `legion` tool's arguments, as far as a `register_gate` call names its op
 * (packages/pi-legion/src/tools.ts). */
const RegisterGateCall = z.looseObject({ op: z.literal("register_gate") });

/** A `write` call's arguments, as far as a write to a tool's `xd://` device names them: the
 * device's path, and the tool's arguments as JSON text. */
const DeviceWrite = z.looseObject({ path: z.string(), content: z.string() });

/** An `eval` call's arguments, as far as the stage reads its cell: its code, and its language,
 * `py` for Python and JavaScript otherwise. */
const EvalCode = z.looseObject({ code: z.string(), language: z.string().optional() });

/** A place where an eval cell reaches the `legion` tool: its spelling in the cell, and the op its
 * call names as a literal there, or null where the cell names none there that the stage reads. */
type LegionReach = { spelling: string; op: string | null };

/**
 * Each place where `code`, a JavaScript eval cell, reaches the `legion` tool, read on its syntax
 * tree as controller-p0-envoy-intake.ts reads the Envoy tools. It reads a call of `tool.legion`,
 * `tool["legion"]` or `tool.legion?.()`, of a `legion` variable or of a member of `tool` that no
 * literal names, with the op of its one plain object argument; and a `write` call whose path is
 * `xd://legion`, with the op of its content where that is a string literal holding JSON. A
 * serializer or a dynamic property can change what reaches the tool, so any other argument or
 * content, and any other such member or variable and the string `xd://legion`, names no op. It
 * reads only these spellings and the literals in the cell's own code, not an alias, `Reflect.get`,
 * a helper or a prototype `toJSON` set in an earlier cell, or a call through built text.
 */
function javascriptReaches(code: string): LegionReach[] {
  const { ts, source, literal } = javascriptCell(code);
  const named = (node: TypeScript.Node) =>
    ts.isPropertyAccessExpression(node)
      ? node.name.text
      : ts.isElementAccessExpression(node)
        ? literal(node.argumentExpression)
        : ts.isIdentifier(node)
          ? node.text
          : undefined;
  const reachesTool = (node: TypeScript.Node) =>
    named(node) === "legion" ||
    (ts.isElementAccessExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === "tool" &&
      literal(node.argumentExpression) === undefined);
  const device = (node: TypeScript.Node) => literal(node)?.trim() === "xd://legion";
  // An object literal's fields by their literal keys. A spread, a computed key, an accessor, a
  // method, or a toJSON or __proto__ key can change what the tool receives, even a literal field
  // written after it, so such an object has no field read.
  const fields = (node: TypeScript.Node | undefined) => {
    const result = new Map<string, TypeScript.Expression>();
    if (node === undefined || !ts.isObjectLiteralExpression(node)) return result;
    for (const property of node.properties) {
      if (!ts.isPropertyAssignment(property) && !ts.isShorthandPropertyAssignment(property))
        return new Map<string, TypeScript.Expression>();
      const name = literal(property.name) ?? named(property.name);
      if (name === undefined || name === "toJSON" || name === "__proto__")
        return new Map<string, TypeScript.Expression>();
      result.set(name, ts.isPropertyAssignment(property) ? property.initializer : property.name);
    }
    return result;
  };
  const opOf = (args: readonly TypeScript.Expression[]) =>
    (args.length === 1 ? literal(fields(args[0]).get("op")) : undefined) ?? null;
  const contentOp = (content: TypeScript.Expression | undefined) => {
    const text = literal(content);
    if (text === undefined) return null;
    const op = memberOf(parsedJson(text), "op");
    return typeof op === "string" ? op : null;
  };
  const reaches: LegionReach[] = [];
  const read = new Set<TypeScript.Node>();
  const visit = (node: TypeScript.Node): void => {
    if (read.has(node)) return;
    if (ts.isCallExpression(node) && reachesTool(node.expression)) {
      reaches.push({ spelling: node.expression.getText(source), op: opOf(node.arguments) });
      read.add(node.expression);
    } else if (ts.isCallExpression(node) && named(node.expression) === "write") {
      const args = fields(node.arguments.length === 1 ? node.arguments[0] : undefined);
      const path = args.get("path");
      if (path !== undefined && device(path)) {
        reaches.push({
          spelling: `${node.expression.getText(source)} to xd://legion`,
          op: contentOp(args.get("content")),
        });
        read.add(path);
      }
    } else if (reachesTool(node) || device(node)) {
      reaches.push({ spelling: node.getText(source), op: null });
      return;
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return reaches;
}

// The script of pythonReaches, which runs after eval-cell.ts's Python helpers.
const PYTHON_LEGION_REACHES = `
def reaches_tool(node):
    if named(node) == 'legion':
        return True
    if isinstance(node, ast.Subscript):
        target, key = node.value, node.slice
    elif getattr_arguments(node):
        target, key = node.args[0], node.args[1]
    else:
        return False
    return isinstance(target, ast.Name) and target.id == 'tool' and literal(key) is None

def device(node):
    return (literal(node) or '').strip() == 'xd://legion'

# An unpacking or a key no literal names can replace any field, so it leaves none read.
def fields(pairs):
    result = {}
    for key, value in pairs:
        if key is None:
            return {}
        result[key] = value
    return result

def content_op(content):
    text = literal(content)
    if text is None:
        return None
    try:
        value = json.loads(text)
    except ValueError:
        return None
    op = value.get('op') if isinstance(value, dict) else None
    return op if isinstance(op, str) else None

code = sys.stdin.buffer.read().decode('utf-8')
try:
    tree = ast.parse(code)
except SyntaxError:
    print(json.dumps([{'spelling': 'a cell that does not parse and names legion', 'op': None}] if 'legion' in code else []))
    sys.exit()
reaches = []
read = set()
for node in ast.walk(tree):
    if not isinstance(node, ast.Call):
        continue
    if reaches_tool(node.func):
        reaches.append({'spelling': ast.unparse(node.func), 'op': literal(arguments(node).get('op'))})
        read.update(ast.walk(node.func))
    elif named(node.func) == 'write':
        args = arguments(node)
        path = args.get('path')
        if path is not None and device(path):
            reaches.append({'spelling': ast.unparse(node.func) + ' to xd://legion', 'op': content_op(args.get('content'))})
            read.add(path)
for node in ast.walk(tree):
    if node not in read and (reaches_tool(node) or device(node)):
        reaches.append({'spelling': ast.unparse(node), 'op': None})
        read.update(ast.walk(node))
print(json.dumps(reaches))
`;

/** The places a Python cell reaches the `legion` tool, as PYTHON_LEGION_REACHES prints them. */
const PythonReaches = z.array(z.strictObject({ spelling: z.string(), op: z.string().nullable() }));

/**
 * Each place where `code`, a Python eval cell, reaches the `legion` tool, read on Python's own
 * syntax tree as javascriptReaches reads a JavaScript cell, `getattr(tool, "legion")` and keyword
 * arguments among the spellings. A cell that does not parse reaches it, with no op, where its code
 * names `legion` at all, since what it calls is unknown.
 */
function pythonReaches(code: string): LegionReach[] {
  return PythonReaches.parse(pythonCell(PYTHON_LEGION_REACHES, code, "the legion tool's calls"));
}

/**
 * How the session's call of the tool `name` with `args` calls the `legion` tool's
 * `register_gate`, in words, or undefined where it does not. A session calls a tool by its name,
 * by a `write` to its device or from eval code: here the `legion` tool naming the op; a write whose
 * path, trimmed, is `xd://legion` and whose content is JSON naming the op; or an eval cell, in
 * JavaScript or in Python (`language: "py"`), that reaches the tool at a place whose op is
 * `register_gate` or no literal the stage reads. A cell's state carries to the next cell, so a
 * call whose arguments an earlier cell built names no op here, and counts.
 */
export function registerGateForm(name: string | undefined, args: unknown): string | undefined {
  switch (name) {
    case "legion":
      return RegisterGateCall.safeParse(args).success ? "through the legion tool" : undefined;
    case "write": {
      const write = DeviceWrite.safeParse(args);
      if (!write.success || write.data.path.trim() !== "xd://legion") return undefined;
      return RegisterGateCall.safeParse(parsedJson(write.data.content)).success
        ? "through a write to xd://legion"
        : undefined;
    }
    case "eval": {
      const cell = EvalCode.safeParse(args);
      if (!cell.success) return undefined;
      const python = cell.data.language === "py";
      const reach = (
        python ? pythonReaches(cell.data.code) : javascriptReaches(cell.data.code)
      ).find(({ op }) => op === null || op === "register_gate");
      if (reach === undefined) return undefined;
      const op = reach.op === null ? "no literal op" : "the op register_gate";
      return `in ${python ? "Python" : "JavaScript"} eval code, by ${reach.spelling}, naming ${op}`;
    }
    default:
      return undefined;
  }
}
