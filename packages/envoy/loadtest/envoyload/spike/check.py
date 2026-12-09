# The spike's presence check of one raw capture of what a NATS server sent a client:
#   python3 check.py <file> [--sid RE] [--subject RE] [--reply RE] [--header RE] [--payload RE]
#                           [--no-payload RE] [--json KEY=VALUE]... [--err RE] [--list]
# It splits the file by the protocol's own framing (each MSG and HMSG frame by the byte counts its
# line states; INFO, PING, PONG, +OK and -ERR lines), and prints one JSON line: the frames, the
# frames that match every given test (--sid, --subject and --reply match the frame's whole SID,
# subject and reply, the others search the frame's headers or payload; --no-payload holds a frame
# whose payload does not match; each --json holds a frame whose payload is a JSON object whose KEY
# holds the JSON VALUE, of the same JSON type), the -ERR lines that match --err, and whether the
# file ends inside a frame (truncated), which the spike reports as a broken capture. With --list it
# also prints the SID, subject and reply of each matching frame, so that the spike can join two
# captures by them. It judges presence alone: the harness's readers of these captures are written
# against them later, and this check parses a payload only for a --json test.
import json, re, sys


def holds(payload, fields):
    try:
        value = json.loads(payload)
    except ValueError:
        return False
    return isinstance(value, dict) and all(
        key in value and type(value[key]) is type(want) and value[key] == want for key, want in fields)


def main(argv):
    path, tests, fields, listed = argv[1], {}, [], None
    i = 2
    while i < len(argv):
        name = argv[i]
        if name == "--list":
            listed = []
            i += 1
            continue
        if name not in ("--sid", "--subject", "--reply", "--header", "--payload", "--no-payload", "--json", "--err") or i + 1 >= len(argv):
            sys.exit("check.py: unknown or incomplete test " + repr(name))
        if name == "--json":
            key, eq, value = argv[i + 1].partition("=")
            try:
                if not key or not eq:
                    raise ValueError(argv[i + 1])
                fields.append((key, json.loads(value)))
            except ValueError:
                sys.exit("check.py: --json takes KEY=<a JSON value>, not " + repr(argv[i + 1]))
        else:
            tests[name] = re.compile(argv[i + 1].encode(), re.S)
        i += 2
    with open(path, "rb") as f:
        data = f.read()
    frames = matching = errors = 0
    truncated, pos = False, 0
    while pos < len(data):
        end = data.find(b"\r\n", pos)
        if end < 0:
            truncated = data[pos:].strip() != b""
            break
        line, pos = data[pos:end], end + 2
        parts = line.split(b" ")
        if parts[0] in (b"MSG", b"HMSG"):
            try:
                if parts[0] == b"MSG" and len(parts) in (4, 5):
                    hdr, total = 0, int(parts[-1])
                elif parts[0] == b"HMSG" and len(parts) in (5, 6):
                    hdr, total = int(parts[-2]), int(parts[-1])
                else:
                    raise ValueError(line)
            except ValueError:
                truncated = True
                break
            if pos + total + 2 > len(data):
                truncated = True
                break
            subject, sid = parts[1], parts[2]
            reply = parts[3] if len(parts) == (5 if parts[0] == b"MSG" else 6) else b""
            headers, payload = data[pos:pos + hdr], data[pos + hdr:pos + total]
            pos += total + 2
            frames += 1
            ok = True
            if "--sid" in tests and not tests["--sid"].fullmatch(sid):
                ok = False
            if "--subject" in tests and not tests["--subject"].fullmatch(subject):
                ok = False
            if "--reply" in tests and not tests["--reply"].fullmatch(reply):
                ok = False
            if "--header" in tests and not tests["--header"].search(headers):
                ok = False
            if "--payload" in tests and not tests["--payload"].search(payload):
                ok = False
            if "--no-payload" in tests and tests["--no-payload"].search(payload):
                ok = False
            if fields and not holds(payload, fields):
                ok = False
            if ok:
                matching += 1
                if listed is not None:
                    listed.append({"sid": sid.decode("utf-8", "replace"), "subject": subject.decode("utf-8", "replace"),
                                   "reply": reply.decode("utf-8", "replace")})
        elif parts[0] == b"-ERR" and "--err" in tests and tests["--err"].search(line):
            errors += 1
    out = {"file": path, "frames": frames, "matching": matching, "errors": errors, "truncated": truncated}
    if listed is not None:
        out["listed"] = listed
    print(json.dumps(out))


if __name__ == "__main__":
    main(sys.argv)
