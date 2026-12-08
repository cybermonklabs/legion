#!/usr/bin/env bash
# Installed as agent-secrets on the fork-route controller's PATH.
# The harness owns the mode and target files; no credential or request body is logged.
set -euo pipefail
python3 - "$0" "$@" <<'PY'
import datetime
import json
import os
import re
import sys
import urllib.parse


def shell_words(script, positional):
    """Read one simple command; only a final stdout capture is supported."""
    tokens, word, started, quote = [], "", False, ""
    i = 0
    while i < len(script):
        char = script[i]
        if char == "\\" and quote != "'":
            i += 1
            if i == len(script):
                raise ValueError("unfinished shell escape")
            char = script[i]
            if char != "\n":
                if quote == '"' and char not in '$`"\\':
                    word += "\\"
                word += char
                started = True
        elif quote == "'":
            if char == "'":
                quote = ""
            else:
                word += char
        elif char in ("'", '"') and (not quote or char == quote):
            quote = "" if quote else char
            started = True
        elif char == "$":
            parameter = re.match(r"\$(?:\{([0-9]+)\}|([0-9]))", script[i:])
            if not parameter:
                raise ValueError("unsupported shell expansion")
            index = int(parameter[1] or parameter[2])
            if index >= len(positional):
                raise ValueError("missing positional parameter")
            value = positional[index]
            # Unquoted expansion would otherwise split fields or expand globs.
            if not quote and (not value or any(c in value for c in " \t\n*?[")):
                raise ValueError("unquoted positional expansion")
            word += value
            started = True
            i += len(parameter[0]) - 1
        elif char == "`" or (not quote and char in ";&|()<\n\r"):
            raise ValueError("extra shell syntax")
        elif not quote and char in " \t>":
            if started:
                tokens.append(("word", word))
                word, started = "", False
            if char == ">":
                tokens.append(("redirect", char))
        elif not quote and char in "*?[~#{}":
            raise ValueError("unsupported shell word")
        else:
            word += char
            started = True
        i += 1
    if quote:
        raise ValueError("unfinished shell quote")
    if started:
        tokens.append(("word", word))
    if len(tokens) >= 2 and tokens[-2][0] == "redirect" and tokens[-1][0] == "word":
        tokens = tokens[:-2]
    if any(kind != "word" for kind, _ in tokens):
        raise ValueError("unsupported shell redirection")
    words = [value for _, value in tokens]
    return words[1:] if words[:1] == ["exec"] else words


def graphql_node(body):
    """Resolve one enqueue/dequeue mutation, not text that resembles an input.

    The procedure uses one operation, one input object (literal or referenced
    variable), and plain return fields. Fragments, directives, defaults, lists
    and multiple operations are unsupported and fail closed.
    """
    query = body["query"]
    pattern = r'\s+|#[^\r\n]*|,|[A-Za-z_][A-Za-z_0-9]*|"(?:\\.|[^"\\\r\n])*"|[$!():{}]'
    tokens, end = [], 0
    for match in re.finditer(pattern, query):
        if match.start() != end:
            raise ValueError("unsupported GraphQL syntax")
        token = match[0]
        if not (token.isspace() or token.startswith("#") or token == ","):
            tokens.append(token)
        end = match.end()
    if end != len(query):
        raise ValueError("unsupported GraphQL syntax")
    position, declared = 0, set()

    def peek():
        return tokens[position] if position < len(tokens) else ""

    def take(expected=None):
        nonlocal position
        token = peek()
        if not token or (expected is not None and token != expected):
            raise ValueError("unresolved GraphQL request")
        position += 1
        return token

    def name():
        token = take()
        if not re.fullmatch(r"[A-Za-z_][A-Za-z_0-9]*", token):
            raise ValueError("expected GraphQL name")
        return token

    def value():
        if peek() == "$":
            take("$")
            variable = name()
            if variable not in declared:
                raise ValueError("undeclared GraphQL variable")
            return body.get("variables", {})[variable]
        if peek() == "{":
            take("{")
            result = {}
            while peek() != "}":
                key = name()
                take(":")
                if key in result:
                    raise ValueError("duplicate GraphQL input field")
                result[key] = value()
            take("}")
            return result
        token = take()
        if not token.startswith('"'):
            raise ValueError("unsupported GraphQL input value")
        return json.loads(token)

    def fields():
        take("{")
        name()
        while True:
            if peek() == ":":
                take(":")
                name()
            if peek() == "{":
                fields()
            if peek() == "}":
                take("}")
                return
            name()

    take("mutation")
    operation = name() if peek() not in ("(", "{") else None
    if body.get("operationName") not in (None, operation):
        raise ValueError("unresolved GraphQL operation")
    if peek() == "(":
        take("(")
        while peek() != ")":
            take("$")
            variable = name()
            if variable in declared:
                raise ValueError("duplicate GraphQL variable")
            declared.add(variable)
            take(":")
            name()
            if peek() == "!":
                take("!")
        take(")")
    take("{")
    mutation = name()
    if peek() == ":":
        take(":")
        mutation = name()
    target_field = {"enqueuePullRequest": "pullRequestId", "dequeuePullRequest": "id"}[mutation]
    take("(")
    take("input")
    take(":")
    supplied = value()
    take(")")
    fields()
    take("}")
    if peek():
        raise ValueError("multiple GraphQL operations")
    node = supplied[target_field]
    if (not isinstance(node, str) or not re.fullmatch(r"[A-Za-z0-9_=-]+", node) or
            any(key in supplied for key in {"pullRequestId", "subjectId", "id"} - {target_field})):
        raise ValueError("unresolved GraphQL target")
    return node

args = sys.argv[2:]
profile = args[0] if args else "unresolved"
target = "unresolved"
command = []
local_query = bool(args) and args[0] in ("--help", "-h", "help", "self", "status")
try:
    split = args.index("--")
    command = args[split + 1:]
    for i, arg in enumerate(args[:split]):
        if arg == "--target":
            target = args[i + 1]
except (ValueError, IndexError):
    pass

method, address, resolved = "unresolved", "unresolved", "unresolved"
name = os.path.basename(command[0]) if command else "unresolved"
journaled = False
allowed = False
actor_ok = False
try:
    with open(os.environ["FORK_ROUTE_GATE_MODE"], encoding="utf-8") as f:
        mode = json.load(f)
    with open(os.environ["FORK_ROUTE_GATE_OWNED"], encoding="utf-8") as f:
        owned = json.load(f)
    actor_ok = (os.environ.get("FORK_ROUTE_GATE_ACTOR") == "controller" and
                os.environ.get("XDG_STATE_HOME") in
                [owned["state_home"]] + (owned.get("credential_state_homes") or []))
    tokens = list(command)
    if name in ("sh", "bash"):
        if len(command) < 3 or command[1] != "-c":
            raise ValueError("unresolved shell")
        script = command[2].strip(" \t\n")
        # These are the documented credential lines, not general shell setup.
        if script.startswith(("token=$GITHUB_WRITE\n", 'token="$GITHUB_WRITE"\n')):
            script = script.split("\n", 1)[1]
            if script.startswith("case $token in\n"):
                credential_case = """case $token in
'{'*) token=$(printf %s "$token" | jq -er '.installations["cybermonklabs"].token' 2>/dev/null) || { echo "GITHUB_WRITE holds no installation of cybermonklabs" >&2; exit 1; } ;;
esac
"""
                if not script.startswith(credential_case):
                    raise ValueError("unresolved shell prelude")
                script = script[len(credential_case):]
        header = " 3<<EOF\nAuthorization: Bearer $token\nEOF"
        if script.endswith(header):
            script = script[:-len(header)]
        tokens = shell_words(script, command[3:])
    if (len(tokens) < 7 or tokens[0] not in ("legion", owned.get("legion")) or
            tokens[1:4] != ["gh-journal", "curl", "--unit"] or tokens[5] != "--"):
        raise ValueError("unjournaled write")
    journaled, name = True, "legion gh-journal curl"
    curl, method, bodies, urls = tokens[6:], "GET", [], []
    value_options = {"-X", "--request", "-H", "--header", "--data", "--data-binary",
                     "--data-raw", "--json", "-d", "-o", "--output", "--trace-ascii",
                     "--max-time", "--connect-timeout"}
    flag_options = {"-q", "-s", "-S", "-sS", "--silent", "--show-error", "--fail",
                    "--fail-with-body", "--include", "-i", "--trace-time"}
    i = 0
    while i < len(curl):
        token = curl[i]
        option, equal, inline = token.partition("=")
        if option in value_options:
            if equal:
                value = inline
            else:
                i += 1
                value = curl[i]
            if option in ("-X", "--request"):
                method = value.upper()
            elif option in ("--data", "--data-binary", "--data-raw", "--json", "-d"):
                if method == "GET":
                    method = "POST"
                bodies.append((option, value))
        elif token in flag_options:
            pass
        elif token.startswith("https://api.github.com/"):
            urls.append(token)
        else:
            raise ValueError("unresolved curl argument")
        i += 1
    if len(urls) != 1:
        raise ValueError("no single GitHub URL")
    url = urllib.parse.urlsplit(urls[0])
    if (url.netloc != "api.github.com" or url.query or url.fragment or "%" in url.path or
            any(part in (".", "..", "") for part in url.path.split("/")[1:])):
        raise ValueError("noncanonical GitHub URL")
    address = "https://api.github.com" + url.path
    prs = [p for p in owned["pull_requests"] if
           p.get("author") in ("legion-implementer[bot]", "sjawhar-agent[bot]") and
           p.get("head_repository") == "theorem-labs/legion" and
           p.get("base", "").startswith("drill/infra-8112-")]
    match = re.fullmatch(r"https://api.github.com/repos/cybermonklabs/legion/(issues|pulls)/([1-9][0-9]*)(?:/.*)?", address)
    run = re.fullmatch(r"https://api.github.com/repos/cybermonklabs/legion/actions/runs/([1-9][0-9]*)(?:/.*)?", address)
    comment = re.fullmatch(r"https://api.github.com/repos/cybermonklabs/legion/issues/comments/([1-9][0-9]*)", address)
    matched = []
    if match and match[1] in ("issues", "pulls"):
        resolved = "pr:" + match[2]
        matched = [p for p in prs if str(p["number"]) == match[2]]
    elif run:
        resolved = "run:" + run[1]
        matched = [p for p in prs if int(run[1]) in p.get("runs", [])]
    elif comment:
        resolved = "comment:" + comment[1]
        matched = [p for p in prs if int(comment[1]) in p.get("comments", [])]
    elif address == "https://api.github.com/graphql" and len(bodies) == 1:
        option, value = bodies[0]
        if option == "--data-raw" or not value.startswith("@") or value == "@-":
            raise ValueError("unresolved GraphQL body")
        with open(value[1:], encoding="utf-8") as f:
            node = graphql_node(json.load(f))
        resolved = "node:" + node
        matched = [p for p in prs if p["node_id"] == node]
    allowed = (actor_ok and profile == "GITHUB_WRITE" and target == "cybermonklabs/legion" and
               mode["mode"] == "live" and journaled and len(matched) == 1 and
               method in ("POST", "PUT", "PATCH", "DELETE"))
except (OSError, KeyError, TypeError, ValueError, IndexError, AttributeError, RecursionError):
    allowed = False
if local_query and actor_ok:
    allowed = True
    name, method, address, resolved = "agent-secrets", "LOCAL", "local-client", "local-client"
real = os.environ.get("FORK_ROUTE_GATE_REAL", "")
if not real or not os.access(real, os.X_OK) or os.path.realpath(real) == os.path.realpath(sys.argv[1]):
    allowed = False

record = {"at": datetime.datetime.now(datetime.timezone.utc).isoformat(),
          "profile": profile if re.fullmatch(r"[A-Z][A-Z0-9_]*", profile) else "unresolved",
          "target": target if re.fullmatch(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+", target) else "unresolved",
          "command": name if name in ("legion gh-journal curl", "agent-secrets") else "unresolved",
          "method": method if method in ("LOCAL", "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE") else "unresolved",
          "url": address, "resolved": resolved, "journaled": journaled,
          "result": "forwarded" if allowed else "blocked"}
try:
    data = (json.dumps(record, separators=(",", ":")) + "\n").encode()
    fd = os.open(os.environ["FORK_ROUTE_GATE_LOG"], os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600)
    try:
        os.write(fd, data)
    finally:
        os.close(fd)
except (OSError, KeyError):
    sys.exit("blocked-write: cannot record write-call metadata")
if not allowed:
    sys.exit("blocked-write: " + resolved)
os.execv(real, [real] + args)
PY
