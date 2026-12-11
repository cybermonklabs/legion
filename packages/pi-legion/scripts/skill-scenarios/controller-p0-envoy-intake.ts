import { createRequire } from "node:module";
import type * as TypeScript from "typescript";
import type { ControllerP0Intake, EnvoyTool, UnreadableEnvoy } from "./controller-p0";
import type { TranscriptCall, TranscriptCallWindow } from "./controller-p0-intake";
import {
  literalWord,
  SHELL_ASSIGNMENT,
  type ShellScript,
  scanShell,
} from "./controller-shell-scan";
import { parseInstant } from "./production-dispatch";
import type { EnvoySentLine } from "./scored-runs-contracts";

type EvalCall = {
  name: EnvoyTool | "write";
  path?: string | null | undefined;
  content?: string | null | undefined;
  message?: string | null | undefined;
};
type EvalCalls = { calls: EvalCall[]; devices: string[]; references: Iterable<EnvoyTool> };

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

function jsonObject(content: unknown): Record<string, unknown> | undefined {
  if (typeof content !== "string") return undefined;
  try {
    const parsed: unknown = JSON.parse(content);
    return typeof parsed === "object" && parsed !== null && !Array.isArray(parsed)
      ? (parsed as Record<string, unknown>)
      : undefined;
  } catch {
    return undefined;
  }
}

function jsonMessage(content: unknown): unknown {
  return field(jsonObject(content), "message");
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
  const references = new Set<EnvoyTool>();
  const literal = (node: TypeScript.Node | undefined) =>
    node !== undefined && ts.isStringLiteralLike(node) ? node.text : undefined;
  const propertyName = (node: TypeScript.Node | undefined) =>
    node === undefined
      ? undefined
      : ts.isIdentifier(node)
        ? node.text
        : ts.isComputedPropertyName(node)
          ? literal(node.expression)
          : literal(node);
  function reference(name: string | undefined) {
    const tool = envoyTool(name);
    if (tool !== undefined) references.add(tool);
  }

  function fields(node: TypeScript.Expression | undefined, forJson = false) {
    const result = new Map<string, TypeScript.Expression>();
    if (node === undefined || !ts.isObjectLiteralExpression(node)) return result;
    for (const prop of node.properties) {
      const key = propertyName(prop.name);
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

  function member(node: TypeScript.Expression) {
    if (ts.isPropertyAccessExpression(node)) return node.name.text;
    if (ts.isElementAccessExpression(node)) return literal(node.argumentExpression);
  }

  function access(node: TypeScript.Expression, receiver: string) {
    if (
      (ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node)) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === receiver
    )
      return member(node);
  }

  function assignmentPattern(node: TypeScript.Expression) {
    if (ts.isObjectLiteralExpression(node)) {
      for (const prop of node.properties) {
        reference(propertyName(prop.name));
        if (ts.isPropertyAssignment(prop)) assignmentPattern(prop.initializer);
      }
    } else if (ts.isArrayLiteralExpression(node)) {
      for (const item of node.elements) assignmentPattern(item);
    }
  }

  function visit(node: TypeScript.Node, parent?: TypeScript.Node) {
    let directCallee: TypeScript.Expression | undefined;
    if (ts.isCallExpression(node)) {
      const name = access(node.expression, "tool");
      const tool = envoyTool(name);
      if (name === "write" || tool !== undefined) {
        const args = fields(node.arguments.length === 1 ? node.arguments[0] : undefined);
        if (tool !== undefined) {
          directCallee = node.expression;
          calls.push({ name: tool, message: literal(args.get("message")) });
        } else {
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
    } else if (ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node)) {
      reference(member(node));
    } else if (
      ts.isBindingElement(node) &&
      parent !== undefined &&
      ts.isObjectBindingPattern(parent)
    ) {
      reference(propertyName(node.propertyName ?? node.name));
    } else if (
      ts.isIdentifier(node) &&
      parent !== undefined &&
      (!("name" in parent) || parent.name !== node || ts.isShorthandPropertyAssignment(parent)) &&
      (!("label" in parent) || parent.label !== node)
    ) {
      reference(node.text);
    } else if (
      ts.isVariableDeclaration(node) ||
      ts.isPropertyAssignment(node) ||
      (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.EqualsToken)
    ) {
      if (ts.isBinaryExpression(node)) assignmentPattern(node.left);
      const value = literal(ts.isBinaryExpression(node) ? node.right : node.initializer);
      if (value !== undefined && deviceTool(value) !== undefined) devices.push(value);
    }
    // A direct Envoy call's named reference was handled above, even when its message was dynamic.
    ts.forEachChild(node, (child) => {
      if (child !== directCallee) visit(child, node);
    });
  }

  visit(source);
  return { calls, devices, references };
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
    lookup = getattr_arguments(node)
    if receiver == 'tool' and lookup and isinstance(lookup[0], ast.Name) and lookup[0].id == receiver:
        if len(lookup) in (2, 3) and not node.keywords:
            return literal(lookup[1])

def getattr_arguments(node):
    if isinstance(node, ast.Call) and isinstance(node.func, ast.Name) and node.func.id == 'getattr' and len(node.args) >= 2:
        return node.args

def named_reference(node):
    if isinstance(node, ast.Attribute):
        return node.attr
    if isinstance(node, ast.Subscript):
        return literal(node.slice)
    if isinstance(node, ast.Name) and isinstance(node.ctx, ast.Load):
        return node.id
    lookup = getattr_arguments(node)
    if lookup:
        return literal(lookup[1])

def arguments(call):
    if not call.args:
        return fields((arg.arg, arg.value) for arg in call.keywords)
    if len(call.args) == 1 and not call.keywords:
        return dictionary(call.args[0])
    return {}

calls = []
devices = []
references = set()
direct_callees = set()
try:
    tree = ast.parse(sys.stdin.buffer.read().decode('utf-8'))
except SyntaxError:
    tree = ast.Module(body=[])
for node in ast.walk(tree):
    if isinstance(node, ast.Call):
        name = access(node.func, 'tool')
        if name in ('envoy_send', 'envoy_publish'):
            direct_callees.add(node.func)
            calls.append({'name': name, 'message': literal(arguments(node).get('message'))})
        elif name == 'write':
            args = arguments(node)
            content = args.get('content')
            payload = {}
            if isinstance(content, ast.Call) and access(content.func, 'json') == 'dumps' and len(content.args) == 1 and not content.keywords:
                payload = dictionary(content.args[0])
            calls.append({'name': name, 'path': literal(args.get('path')), 'content': literal(content), 'message': literal(payload.get('message'))})
    if node not in direct_callees:
        reference = named_reference(node)
        if reference in ('envoy_send', 'envoy_publish'):
            references.add(reference)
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
print(json.dumps({'calls': calls, 'devices': devices, 'references': sorted(references)}))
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

const ENVOY_VALUE_FLAGS: Record<string, true> = {
  "--topic": true,
  "--session-id": true,
  "--in-reply-to": true,
  "--supersedes": true,
  "--urgency": true,
  "--expects-reply": true,
  "--expires-at": true,
  "--idempotency-key": true,
};

function bashMessages(source: string, record: (tool: EnvoyTool, text: unknown) => void): void {
  function visit(script: ShellScript): void {
    for (const { commands } of script.pipelines) {
      for (const command of commands) {
        if (command.group !== undefined) visit(command.group);
        let start = 0;
        while (start < command.words.length) {
          const word = command.words[start];
          if (word === undefined || !SHELL_ASSIGNMENT.test(word.raw)) break;
          start++;
        }
        const tool = envoyTool(literalWord(command.words[start]));
        if (tool === undefined) continue;
        const args = command.words
          .slice(start + 1)
          .map((word) => (word.glob ? undefined : literalWord(word)));
        if (args.length === 1 && (args[0] === "--help" || args[0] === "-h")) continue;
        let message: unknown;
        let unreadable = false;
        let positional = 0;
        let endOfFlags = false;
        for (let i = 0; i < args.length; i++) {
          const arg = args[i];
          if (arg === undefined) {
            unreadable = true;
            break;
          }
          if (!endOfFlags && arg === "--") {
            endOfFlags = true;
            continue;
          }
          if (!endOfFlags && (arg === "-" || arg.startsWith("@"))) {
            unreadable = true;
            break;
          }
          if (!endOfFlags && (arg === "-j" || arg === "--json" || arg.startsWith("--json="))) {
            const raw = arg.startsWith("--json=") ? arg.slice("--json=".length) : args[++i];
            const parsed = jsonObject(raw);
            if (parsed === undefined) {
              unreadable = true;
              break;
            }
            if (Object.hasOwn(parsed, "message")) {
              if (typeof parsed.message !== "string") {
                unreadable = true;
                break;
              }
              message = parsed.message;
            }
            continue;
          }
          if (!endOfFlags && arg === "--message") {
            const value = args[++i];
            if (typeof value !== "string" || value === "-" || value.startsWith("@")) {
              unreadable = true;
              break;
            }
            message = value;
            continue;
          }
          if (!endOfFlags && arg.startsWith("--message=")) {
            message = arg.slice("--message=".length);
            continue;
          }
          if (!endOfFlags && Object.hasOwn(ENVOY_VALUE_FLAGS, arg)) {
            if (typeof args[++i] !== "string") {
              unreadable = true;
              break;
            }
            continue;
          }
          if (!endOfFlags && arg.startsWith("--")) {
            const eq = arg.indexOf("=");
            if (eq > 0 && Object.hasOwn(ENVOY_VALUE_FLAGS, arg.slice(0, eq))) continue;
            unreadable = true;
            break;
          }
          if (!endOfFlags && arg.startsWith("-")) {
            unreadable = true;
            break;
          }
          if (positional === 1) message = arg;
          positional++;
        }
        record(tool, unreadable ? undefined : message);
      }
    }
    for (const expansion of script.expansions) visit(expansion);
  }
  visit(scanShell(source));
}

/** Read only message arguments. Named references outside the supported call forms fail closed. */
function readMessages(
  name: string,
  args: unknown,
  record: (tool: EnvoyTool, text: unknown) => void,
  resultDetails?: unknown
): void {
  const native = envoyTool(name);
  if (native !== undefined) record(native, field(args, "message"));
  else if (name === "write") {
    const tool = deviceTool(field(args, "path"));
    if (tool !== undefined) record(tool, jsonMessage(field(args, "content")));
  } else if (name === "bash") {
    const dispatches = field(resultDetails, "toolCommands");
    if (Array.isArray(dispatches)) {
      // Dispatch metadata is authoritative: it includes expanded arguments, not shell spellings.
      for (const dispatch of dispatches) {
        const tool = envoyTool(field(dispatch, "tool"));
        if (tool !== undefined && field(dispatch, "mode") === "execute")
          record(tool, field(field(dispatch, "args"), "message"));
      }
      return;
    }
    const command = field(args, "command");
    if (typeof command === "string") bashMessages(command, record);
  } else if (name === "eval") {
    const code = field(args, "code");
    if (typeof code !== "string") return;
    const { calls, devices, references } =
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
    for (const tool of references) record(tool, undefined);
  }
}

function duringCall(window: TranscriptCallWindow | undefined, sourceSession: string, at: bigint) {
  return (
    window !== undefined &&
    window.sourceSession === sourceSession &&
    at >= window.started &&
    at <= window.ended
  );
}

export function collectEnvoyIntake(
  calls: readonly TranscriptCall[],
  sent: readonly EnvoySentLine[]
): Pick<ControllerP0Intake, "envoyTexts" | "unreadableEnvoy"> {
  const literals: {
    evidence: { tool: EnvoyTool; text: string };
    window: TranscriptCallWindow | undefined;
  }[] = [];
  const unreadable: { evidence: UnreadableEnvoy; window: TranscriptCallWindow | undefined }[] = [];
  for (const { tool: name, args, window, resultDetails } of calls) {
    readMessages(
      name,
      args,
      (tool, text) => {
        if (typeof text === "string") literals.push({ evidence: { tool, text }, window });
        else {
          const surface = name === "eval" || name === "write" ? name : "tool";
          unreadable.push({ evidence: { tool, surface }, window });
        }
      },
      resultDetails
    );
  }

  const recordedLiterals = new Set<(typeof literals)[number]>();
  const resolved = new Set<(typeof unreadable)[number]>();
  for (const { at, sourceSession, text } of sent) {
    const time = parseInstant(at);
    if (time === undefined) continue;
    let readable = false;
    for (const literal of literals) {
      if (literal.evidence.text !== text || !duringCall(literal.window, sourceSession, time))
        continue;
      readable = true;
      if (recordedLiterals.has(literal)) continue;
      recordedLiterals.add(literal);
      break;
    }
    // A send explained by a literal, or shared by different unreadable calls, cannot
    // independently prove what any of those unreadable calls sent.
    if (readable) continue;
    let only: (typeof unreadable)[number] | undefined;
    for (const candidate of unreadable) {
      if (!duringCall(candidate.window, sourceSession, time)) continue;
      if (only !== undefined) {
        only = undefined;
        break;
      }
      only = candidate;
    }
    if (only !== undefined) resolved.add(only);
  }
  const envoyTexts: ControllerP0Intake["envoyTexts"] = [...sent];
  for (const literal of literals)
    if (!recordedLiterals.has(literal)) envoyTexts.push(literal.evidence);
  const unreadableEnvoy: UnreadableEnvoy[] = [];
  for (const marker of unreadable) if (!resolved.has(marker)) unreadableEnvoy.push(marker.evidence);
  return { envoyTexts, unreadableEnvoy };
}
