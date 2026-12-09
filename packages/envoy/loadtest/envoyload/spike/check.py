# The spike's presence check of one raw capture of what a NATS server sent a client:
#   python3 check.py <file> [--subject RE] [--reply RE] [--header RE] [--payload RE]
#                           [--no-payload RE] [--err RE]
# It splits the file by the protocol's own framing (each MSG and HMSG frame by the byte counts its
# line states; INFO, PING, PONG, +OK and -ERR lines), and prints one JSON line: the frames, the
# frames that match every given test (--subject and --reply match the whole subject, the others
# search the frame's headers or payload; --no-payload holds a frame whose payload does not match),
# the -ERR lines that match --err, and whether the file ends inside a frame (truncated), which the
# spike reports as a broken capture. It judges presence alone: the harness's readers of these
# captures are written against them later, and this check parses no payload.
import json, re, sys


def main(argv):
    path, tests = argv[1], {}
    i = 2
    while i < len(argv):
        name = argv[i]
        if name not in ("--subject", "--reply", "--header", "--payload", "--no-payload", "--err") or i + 1 >= len(argv):
            sys.exit("check.py: unknown or incomplete test " + repr(name))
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
            subject = parts[1]
            reply = parts[3] if len(parts) == (5 if parts[0] == b"MSG" else 6) else b""
            headers, payload = data[pos:pos + hdr], data[pos + hdr:pos + total]
            pos += total + 2
            frames += 1
            ok = True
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
            if ok:
                matching += 1
        elif parts[0] == b"-ERR" and "--err" in tests and tests["--err"].search(line):
            errors += 1
    print(json.dumps({"file": path, "frames": frames, "matching": matching, "errors": errors, "truncated": truncated}))


if __name__ == "__main__":
    main(sys.argv)
