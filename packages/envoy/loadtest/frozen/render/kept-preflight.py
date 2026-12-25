import base64
import binascii
import hashlib
import re
import subprocess
import sys


def check(script, repo, ref):
    encoded = re.findall(r"^printf '%s' '([^']*)' \| base64 -d > \"\$src/ckept\.re\" \|\| exit 3$", script, re.M)
    digests = re.findall(r"^printf '%s  %s\\n' '([0-9a-f]{64})' \"\$src/ckept\.re\" \| sha256sum -c - \|\| exit 3$", script, re.M)
    if len(encoded) != 1 or len(digests) != 1:
        raise ValueError("kept-nv needs one embedded c-kept selector and one sha256 check")
    try:
        selector = base64.b64decode(encoded[0], validate=True)
    except (ValueError, binascii.Error) as error:
        raise ValueError("kept-nv c-kept selector is not valid base64") from error
    if hashlib.sha256(selector).hexdigest() != digests[0]:
        raise ValueError("kept-nv c-kept selector does not match its sha256 check")
    if not re.fullmatch(rb"\^\(Test[A-Z][A-Za-z0-9_]*(?:\|Test[A-Z][A-Za-z0-9_]*)*\)\$", selector):
        raise ValueError("kept-nv c-kept selector must list exact top-level test names")
    names = selector.decode("ascii")[2:-2].split("|")
    if len(names) != len(set(names)):
        raise ValueError("kept-nv c-kept selector repeats a test name")
    paths = [f":(glob)packages/envoy/internal/dispatch/{package}/*_test.go" for package in ("refs", "api", "docs", "store")]
    found = subprocess.run(
        ["/usr/bin/git", f"--git-dir={repo}", "grep", "-hoE", r"^func Test[A-Za-z0-9_]+\(", ref, "--", *paths],
        text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
    )
    if found.returncode not in (0, 1):
        raise ValueError(f"cannot read c-kept test declarations at {ref}: {found.stderr.strip()}")
    declared = {line[5:-1] for line in found.stdout.splitlines()}
    missing = sorted(set(names) - declared)
    if missing:
        raise ValueError(f"kept-nv names tests that {ref} does not hold in refs/api/docs/store: {' '.join(missing)}")


if __name__ == "__main__":
    try:
        check(sys.stdin.read(), *sys.argv[1:])
    except (OSError, ValueError) as error:
        print(f"step1.sh: {error}", file=sys.stderr)
        sys.exit(1)
