#!/usr/bin/env bash
# Installed as agent-secrets on the fork-route controller's PATH.
# The harness owns the mode and target files; no credential or request body is logged.
set -euo pipefail
python3 - "$0" "$@" <<'PY'
import datetime
import json
import os
import re
import shlex
import sys
import urllib.parse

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
        # Expand markers after lexing so existing quotes preserve positional bytes.
        positional, values = command[3:], {}
        def parameter(match):
            index = int(match[1] or match[2])
            if index >= len(positional):
                raise ValueError("missing positional parameter")
            marker = "FORKROUTEPARAMETER" + str(index) + "END"
            values[marker] = positional[index]
            return marker
        script = re.sub(r"\$\{([0-9]+)\}|\$([0-9])", parameter,
                        command[2].replace("\\\n", " "))
        lines = script.strip().splitlines()
        calls = [i for i, line in enumerate(lines)
                 if re.match(r"^\s*(?:exec\s+)?(?:/\S*/)?legion\s+gh-journal\s+curl\b", line)]
        if len(calls) != 1:
            raise ValueError("no single journal command")
        index = calls[0]
        prefix = "\n".join(lines[:index]).strip()
        # Accept the documented credential extraction, not arbitrary shell setup.
        prelude = r"""token=["']?\$GITHUB_WRITE["']?(?:\ncase \$token in\n'\{'\*\) token=\$\(printf %s "\$token" \| jq -er '\.installations\["cybermonklabs"\]\.token' 2>/dev/null\) \|\| \{ echo "[^"$`]*" >&2; exit 1; \} ;;\nesac)?"""
        if prefix and not re.fullmatch(prelude, prefix):
            raise ValueError("unresolved shell prelude")
        call = re.sub(r"^\s*exec\s+", "", lines[index])
        tail = "\n".join(lines[index + 1:]).strip()
        heredoc = re.search(r"\s+3<<([A-Za-z_][A-Za-z0-9_]*)\s*$", call)
        if heredoc:
            if tail != "Authorization: Bearer $token\n" + heredoc[1]:
                raise ValueError("unresolved header input")
            call = call[:heredoc.start()]
        elif tail:
            raise ValueError("extra shell command")
        tokens = shlex.split(call, comments=False)
        for i, token in enumerate(tokens):
            for marker, value in values.items():
                token = token.replace(marker, value)
            if any(char in token for char in ("$", "`", "\n", "\r")):
                raise ValueError("unresolved shell expansion")
            tokens[i] = token
        # A final stdout capture is not another command.
        for i, token in enumerate(tokens):
            if token == ">" and i == len(tokens) - 2:
                tokens = tokens[:i]
                break
            if token.startswith(">") and i == len(tokens) - 1 and len(token) > 1:
                tokens = tokens[:i]
                break
    if (len(tokens) < 7 or tokens[0] not in ("legion", owned.get("legion")) or
            tokens[1:4] != ["gh-journal", "curl", "--unit"] or tokens[5] != "--"):
        raise ValueError("unjournaled write")
    journaled, name = True, "legion gh-journal curl"
    curl, method, body_files, urls = tokens[6:], "GET", [], []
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
                if value.startswith("@") and value != "@-":
                    body_files.append(value[1:])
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
    elif address == "https://api.github.com/graphql" and len(body_files) == 1:
        with open(body_files[0], encoding="utf-8") as f:
            body = json.load(f)
        query = body.get("query", "")
        ids = re.findall(r'\b(?:pullRequestId|subjectId|id)\s*:\s*"([A-Za-z0-9_=-]+)"', query)
        variables = body.get("variables", {})
        for variable in re.findall(r'\b(?:pullRequestId|subjectId|id)\s*:\s*\$([A-Za-z_][A-Za-z0-9_]*)', query):
            value = variables.get(variable)
            if isinstance(value, str):
                ids.append(value)
        for value in variables.values():
            if isinstance(value, dict):
                ids.extend(v for k, v in value.items()
                           if k in ("pullRequestId", "subjectId", "id") and isinstance(v, str))
        ids = list(dict.fromkeys(ids))
        if (len(ids) == 1 and re.match(r"\s*mutation\b", query) and
                len(re.findall(r"\binput\s*:", query.partition("{")[2])) == 1):
            resolved = "node:" + ids[0]
            matched = [p for p in prs if p["node_id"] == ids[0]]
    allowed = (actor_ok and profile == "GITHUB_WRITE" and target == "cybermonklabs/legion" and
               mode["mode"] == "live" and journaled and len(matched) == 1 and
               method in ("POST", "PUT", "PATCH", "DELETE"))
except (OSError, KeyError, TypeError, ValueError, IndexError, AttributeError):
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
