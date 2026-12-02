import { createRequire } from "node:module";
import type * as TypeScript from "typescript";
import type { ControllerP0Intake } from "./controller-p0";

type EnvoyTool = ControllerP0Intake["envoyTexts"][number]["tool"];
type EvalCall = {
  name: EnvoyTool | "write";
  path?: string | null | undefined;
  content?: string | null | undefined;
  message?: string | null | undefined;
};
type EvalCalls = { calls: EvalCall[]; devices: string[] };

function envoyTool(name: unknown): EnvoyTool | undefined {
  return name === "envoy_send" || name === "envoy_publish" ? name : undefined;
}

function deviceTool(path: unknown): EnvoyTool | undefined {
  if (typeof path !== "string") return undefined;
  const target = path.trim();
  return target.startsWith("xd://") ? envoyTool(target.slice("xd://".length)) : undefined;
}

function field(value: unknown, key: string): unknown {
  return typeof value === "object" && value !== null && Object.hasOwn(value, key)
    ? (value as Record<string, unknown>)[key]
    : undefined;
}

function jsonMessage(content: unknown): unknown {
  if (typeof content !== "string") return undefined;
  try {
    return field(JSON.parse(content), "message");
  } catch {
    return undefined;
  }
}

const require = createRequire(import.meta.url);

function javascriptCalls(code: string): EvalCalls {
  const ts: typeof TypeScript = require("typescript");
  const source = ts.createSourceFile(
    "envoy-eval.js",
    code,
    ts.ScriptTarget.Latest,
    false,
    ts.ScriptKind.JS
  );
  const calls: EvalCall[] = [];
  const devices: string[] = [];
  const literal = (node: TypeScript.Node | undefined) =>
    node !== undefined && ts.isStringLiteralLike(node) ? node.text : undefined;

  function fields(node: TypeScript.Expression | undefined, forJson = false) {
    const result = new Map<string, TypeScript.Expression>();
    if (node === undefined || !ts.isObjectLiteralExpression(node)) return result;
    for (const prop of node.properties) {
      const name = prop.name;
      const key =
        name === undefined
          ? undefined
          : ts.isIdentifier(name)
            ? name.text
            : ts.isComputedPropertyName(name)
              ? literal(name.expression)
              : literal(name);
      // A JSON serializer can replace the object through toJSON, including an inherited hook.
      if (forJson && (key === undefined || key === "toJSON" || key === "__proto__")) {
        result.clear();
        break;
      }
      // A spread or unknown computed key can overwrite an earlier literal field.
      if (key === undefined) result.clear();
      else if (ts.isPropertyAssignment(prop)) result.set(key, prop.initializer);
      else result.delete(key);
    }
    return result;
  }

  function access(node: TypeScript.Expression, receiver: string) {
    return ts.isPropertyAccessExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === receiver
      ? node.name.text
      : undefined;
  }

  function visit(node: TypeScript.Node) {
    if (ts.isCallExpression(node)) {
      const name = access(node.expression, "tool");
      const tool = envoyTool(name);
      if (name === "write" || tool !== undefined) {
        const args = fields(node.arguments.length === 1 ? node.arguments[0] : undefined);
        if (tool !== undefined) calls.push({ name: tool, message: literal(args.get("message")) });
        else {
          const content = args.get("content");
          // Recognize the spelling of a literal JSON payload; do not call the serializer in the cell.
          const payload =
            content !== undefined &&
            ts.isCallExpression(content) &&
            access(content.expression, "JSON") === "stringify" &&
            content.arguments.length === 1
              ? fields(content.arguments[0], true)
              : undefined;
          calls.push({
            name: "write",
            path: literal(args.get("path")),
            content: literal(content),
            message: literal(payload?.get("message")),
          });
        }
      }
    } else if (
      ts.isVariableDeclaration(node) ||
      ts.isPropertyAssignment(node) ||
      (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.EqualsToken)
    ) {
      const value = literal(ts.isBinaryExpression(node) ? node.right : node.initializer);
      if (value !== undefined && deviceTool(value) !== undefined) devices.push(value);
    }
    ts.forEachChild(node, visit);
  }

  visit(source);
  return { calls, devices };
}

// Python supplies its own syntax tree and string escape rules. The cell is read on stdin and only
// parsed; the isolated interpreter never imports from it, compiles it for execution, or runs it.
const PYTHON_CALLS = `
import ast, json, sys

def literal(value):
    return value.value if isinstance(value, ast.Constant) and isinstance(value.value, str) else None

def fields(pairs):
    result = {}
    for key, value in pairs:
        if key is None:
            result.clear()
        else:
            result[key] = value
    return result

def dictionary(node):
    return fields((literal(key), value) for key, value in zip(node.keys, node.values)) if isinstance(node, ast.Dict) else {}

def access(node, receiver):
    if isinstance(node, ast.Attribute) and isinstance(node.value, ast.Name) and node.value.id == receiver:
        return node.attr

def arguments(call):
    if not call.args:
        return fields((arg.arg, arg.value) for arg in call.keywords)
    if len(call.args) == 1 and not call.keywords:
        return dictionary(call.args[0])
    return {}

calls = []
devices = []
try:
    tree = ast.parse(sys.stdin.buffer.read().decode('utf-8'))
except SyntaxError:
    tree = ast.Module(body=[])
for node in ast.walk(tree):
    if isinstance(node, ast.Call):
        name = access(node.func, 'tool')
        if name in ('envoy_send', 'envoy_publish'):
            calls.append({'name': name, 'message': literal(arguments(node).get('message'))})
        elif name == 'write':
            args = arguments(node)
            content = args.get('content')
            payload = {}
            if isinstance(content, ast.Call) and access(content.func, 'json') == 'dumps' and len(content.args) == 1 and not content.keywords:
                payload = dictionary(content.args[0])
            calls.append({'name': name, 'path': literal(args.get('path')), 'content': literal(content), 'message': literal(payload.get('message'))})
    if isinstance(node, ast.Dict):
        values = node.values
    elif isinstance(node, (ast.Assign, ast.AnnAssign, ast.NamedExpr, ast.keyword)):
        values = [node.value]
    else:
        continue
    for value in values:
        text = literal(value)
        if text is not None and text.strip() in ('xd://envoy_send', 'xd://envoy_publish'):
            devices.append(text)
print(json.dumps({'calls': calls, 'devices': devices}))
`;

function pythonCalls(code: string): EvalCalls {
  const result = Bun.spawnSync(["python3", "-I", "-S", "-c", PYTHON_CALLS], {
    stdin: Buffer.from(code),
    stdout: "pipe",
    stderr: "ignore",
  });
  if (result.exitCode !== 0)
    throw new Error("could not parse Python eval for Envoy message evidence");
  return JSON.parse(result.stdout.toString());
}

/** Keep the message argument alone, or name a recognized surface whose message we cannot read. */
export function collectEnvoyIntake(intake: ControllerP0Intake, name: string, args: unknown): void {
  function record(tool: EnvoyTool, text: unknown) {
    if (typeof text === "string") intake.envoyTexts.push({ tool, text });
    else
      intake.unreadableEnvoy ??= {
        tool,
        surface: name === "eval" || name === "write" ? name : "tool",
      };
  }

  const native = envoyTool(name);
  if (native !== undefined) record(native, field(args, "message"));
  else if (name === "write") {
    const tool = deviceTool(field(args, "path"));
    if (tool !== undefined) record(tool, jsonMessage(field(args, "content")));
  } else if (name === "eval") {
    const code = field(args, "code");
    if (typeof code !== "string" || !/envoy_(?:send|publish)/.test(code)) return;
    const { calls, devices } =
      field(args, "language") === "py" ? pythonCalls(code) : javascriptCalls(code);
    for (const call of calls) {
      if (call.name !== "write") record(call.name, call.message);
      else if (typeof call.path === "string") {
        const tool = deviceTool(call.path);
        if (tool !== undefined) record(tool, call.message ?? jsonMessage(call.content));
      } else {
        // A device assigned in the cell may be the target of this dynamic write. Never treat
        // its text as sent without a literal destination on the call itself.
        const tool = deviceTool(devices[0]);
        if (tool !== undefined) record(tool, undefined);
      }
    }
  }
}
