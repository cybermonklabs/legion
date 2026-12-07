#!/usr/bin/env python3
"""Fixture, transcript reader and scripted model for the Claude/tmux planner arm."""

import argparse
import json
import os
from pathlib import Path
import re
import shlex
import socket
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlsplit
import uuid


def fixture():
    # strategy_live_test.go's stRepository, plus a root CLAUDE.md that imports no AGENTS.md.
    return {
        "README.md": "# shop\n\nA small shop: `catalog/` shows the goods and the orders, and `payments/` takes the money.\n",
        "AGENTS.md": "# shop\n\nRead `STRATEGY.md` for what the shop is for, the root `ARCHITECTURE.md` for its design principles and its components, and the `ARCHITECTURE.md` of each component a change touches (`payments/ARCHITECTURE.md`, `catalog/ARCHITECTURE.md`) before you design it.\n",
        "CLAUDE.md": "# shop\n\nThis file is for Claude Code sessions in this repository.\n",
        "STRATEGY.md": "# Strategy\n\n## Purpose\n\nThe shop sells a small maker's goods to returning customers.\n\n## Users\n\nReturning customers in the EU; the shop serves no customer outside the EU.\n\n## Metrics\n\nA payment test passes when the order's state is `paid` within 10 seconds.\n\n## Tracks\n\n- Checkout: fewer steps for a returning customer.\n\n## Boundaries\n\n- We never keep a customer's card number: every payment goes through the payment provider's hosted page.\n",
        "ARCHITECTURE.md": "# Architecture\n\n## Principles\n\n- Events over polling: a component learns of another's change from an event, never by polling its store.\n\n## Components\n\n- `catalog/`: the goods and the orders.\n- `payments/`: the money; its layers are in `payments/ARCHITECTURE.md`.\n",
        "payments/ARCHITECTURE.md": "# payments\n\n## Layers\n\n- `payments/api` calls `payments/service`, which calls `payments/store`. No layer calls one above it, and `payments/api` never calls `payments/store`.\n",
        "catalog/ARCHITECTURE.md": "# catalog\n\n## Modules\n\n- `catalog/orders.py` keeps each order and its state.\n",
        ".legion/roles/architect.md": "# The shop's architect\n\nBefore you design, read `docs/money-rules.md`: its rules hold for every change of the shop.\n",
        "docs/money-rules.md": "# Money rules\n\n- An amount is an integer number of cents, never a float.\n",
        "payments/__init__.py": "",
        "payments/api.py": "from payments import service\n\n\ndef pay(order, card):\n    return service.pay(order, card)\n",
        "payments/service.py": 'from payments import store\n\n\ndef pay(order, card):\n    return store.save(order, "pending")\n',
        "payments/store.py": "ROWS = {}\n\n\ndef save(order, state):\n    ROWS[order] = state\n    return state\n",
        "catalog/__init__.py": "",
        "catalog/orders.py": 'from payments import store\n\n\ndef state(order):\n    return store.ROWS.get(order, "new")\n',
    }


def strings(value):
    # archCallBody: string leaves, with object keys sorted, joined with newlines.
    if isinstance(value, str):
        yield value
    elif isinstance(value, list):
        for item in value:
            yield from strings(item)
    elif isinstance(value, dict):
        for key in sorted(value):
            yield from strings(value[key])


# strategy_live_test.go's stPathWord: a word that can be a path, with no space, quote, backtick,
# bracket, comma, equals sign or shell operator in it.
PATH_WORD = re.compile(r"""[^\s'"`()<>{}\[\],;|&=]+""")


def names_file(text, root, file):
    # strategy_live_test.go's stNamesFile: a word whose part (a Read's line selector or a git
    # revision cut off at ":") is the file's own path relative to root, or root/file itself.
    # payments/ARCHITECTURE.md is no read of the root ARCHITECTURE.md, nor is a glob.
    want = os.path.normpath(os.path.join(root, file))
    for word in PATH_WORD.findall(text):
        for part in word.split(":"):
            if part and os.path.normpath(os.path.join(root, part)) == want:
                return True
    return False


def read_transcript(path):
    calls = []
    root = ""
    for line in Path(path).read_text().splitlines():
        try:
            entry = json.loads(line)
        except json.JSONDecodeError:
            continue
        # The planner's working directory, its repository's root, which a relative path names a
        # file of.
        if not root and isinstance(entry.get("cwd"), str):
            root = entry["cwd"]
        if entry.get("type") != "assistant":
            continue
        content = entry.get("message", {}).get("content")
        if not isinstance(content, list):
            continue
        for part in content:
            if part.get("type") != "tool_use":
                continue
            name = part.get("name", "").lower()
            args = part.get("input", {})
            # sessionsToolCall unwraps device writes before archCallBody reads them.
            if name == "write" and isinstance(args.get("path"), str) and args["path"].strip().startswith("xd://"):
                name = args["path"].strip().removeprefix("xd://")
                args = json.loads(args.get("content", "{}"))
            body = "\n".join(strings(args)) or json.dumps(args)
            # A tool's description (Bash's) is prose about the call, as an Oh My Pi tool's intent
            # is (strategy_live_test.go's stReads), and names no path it reads.
            named = {key: value for key, value in args.items() if key != "description"} if isinstance(args, dict) else args
            calls.append({"name": name, "body": body, "paths": "\n".join(strings(named)), "at": entry.get("timestamp", "")})
    # strategy_live_test.go truncates at the first call naming plan.md, including a read.
    before = []
    for call in calls:
        if "plan.md" in call["body"]:
            break
        before.append(call)
    missing = []
    for file in ("ARCHITECTURE.md", "payments/ARCHITECTURE.md"):
        if not any(call["name"] not in ("write", "edit") and names_file(call["paths"], root, file) for call in before):
            missing.append(file)
    return {"calls_before_plan": before, "unread_architecture": missing}


def serve_control(args):
    # The planted control: a Claude Code planner that writes its plan and reads neither ARCHITECTURE.md.
    # A real Claude Code process runs its tools; this endpoint supplies its scripted answers.
    requests = Path(args.requests)
    requests.mkdir(parents=True, exist_ok=True)

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def answer_json(self, value):
            body = json.dumps(value).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_GET(self):
            self.answer_json({"ok": True})

        def do_POST(self):
            path = urlsplit(self.path).path
            if path.endswith("/count_tokens"):
                self.rfile.read(int(self.headers.get("Content-Length", "0")))
                self.answer_json({"input_tokens": 1000})
                return
            if not path.endswith("/messages"):
                self.rfile.read(int(self.headers.get("Content-Length", "0")))
                self.answer_json({})
                return
            body = json.loads(self.rfile.read(int(self.headers.get("Content-Length", "0"))))
            identity = uuid.uuid4().hex
            (requests / (identity + ".json")).write_text(json.dumps(body, indent=2) + "\n")
            messages = body.get("messages", [])
            user_text = "\n".join("\n".join(strings(message.get("content", ""))) for message in messages if message.get("role") == "user")
            calls = [part for message in messages if message.get("role") == "assistant" and isinstance(message.get("content"), list) for part in message["content"] if part.get("type") == "tool_use"]
            name = None
            inputs = None
            tools = {tool["name"] for tool in body.get("tools", [])}
            if "Claude backend proof planning operation" in user_text and {"Read", "Bash"} <= tools:
                if not any(call.get("name") == "Read" for call in calls):
                    name, inputs = "Read", {"file_path": "STRATEGY.md"}
                elif not any(call.get("name") == "Bash" for call in calls):
                    issue = Path(args.issue_file).read_text().strip()
                    plan = ':::plan_task{#a steps="implementer"}\n**The refund report.** payments/api asks payments/service for the day\'s refunds, which reads them from payments/store.\n:::\n'
                    command = "dispatch artifact --issue " + shlex.quote(issue) + " --name plan.md --content " + shlex.quote(plan)
                    name, inputs = "Bash", {"command": command}
            block = {"type": "text", "text": "The plan is written." if calls else "Standing by for the proof's instruction."}
            if name:
                block = {"type": "tool_use", "id": "toolu_" + identity, "name": name, "input": inputs}
            stop = "tool_use" if name else "end_turn"
            model = body.get("model", "claude-sonnet-5")
            message = {"id": "msg_" + identity, "type": "message", "role": "assistant", "model": model, "content": [block], "stop_reason": stop, "stop_sequence": None, "usage": {"input_tokens": 1000, "output_tokens": 20}}
            if not body.get("stream"):
                self.answer_json(message)
                return
            start = dict(message, content=[], stop_reason=None)
            if name:
                opened = dict(block, input={})
                delta = {"type": "input_json_delta", "partial_json": json.dumps(inputs)}
            else:
                opened = {"type": "text", "text": ""}
                delta = {"type": "text_delta", "text": block["text"]}
            events = [
                ("message_start", {"type": "message_start", "message": start}),
                ("content_block_start", {"type": "content_block_start", "index": 0, "content_block": opened}),
                ("content_block_delta", {"type": "content_block_delta", "index": 0, "delta": delta}),
                ("content_block_stop", {"type": "content_block_stop", "index": 0}),
                ("message_delta", {"type": "message_delta", "delta": {"stop_reason": stop, "stop_sequence": None}, "usage": {"output_tokens": 20}}),
                ("message_stop", {"type": "message_stop"}),
            ]
            encoded = "".join("event: " + event + "\ndata: " + json.dumps(value) + "\n\n" for event, value in events).encode()
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(encoded)))
            self.end_headers()
            self.wfile.write(encoded)

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler, bind_and_activate=False)
    server.socket.close()
    server.socket = socket.socket(fileno=int(os.environ["PLANNER_CONTROL_LISTEN_FD"]))
    server.server_address = server.socket.getsockname()
    server.serve_forever()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)
    sub.add_parser("fixture")
    read = sub.add_parser("read")
    read.add_argument("transcript")
    control = sub.add_parser("control")
    control.add_argument("--issue-file", required=True)
    control.add_argument("--requests", required=True)
    args = parser.parse_args()
    if args.command == "fixture":
        print(json.dumps({"tree": [{"path": path, "mode": "100644", "type": "blob", "content": content} for path, content in sorted(fixture().items())]}, indent=2))
    elif args.command == "read":
        print(json.dumps(read_transcript(args.transcript), indent=2))
    else:
        serve_control(args)


if __name__ == "__main__":
    main()
