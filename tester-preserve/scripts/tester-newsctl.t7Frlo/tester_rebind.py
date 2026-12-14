"""Tester helpers kept on disk so a lost kernel can reload them: rebind a build-Job driver to a new
head, and preflight every patch it carries against an extracted tree of that head."""
import base64
import re
import subprocess
import zlib

B64 = re.compile(r"['\"]([A-Za-z0-9+/=]{200,})['\"]")


def _decode(lit):
    try:
        raw = base64.b64decode(lit, validate=True)
    except Exception:
        return None, None
    try:
        return zlib.decompress(raw).decode(), "zlib"
    except Exception:
        pass
    try:
        return raw.decode(), "plain"
    except Exception:
        return None, None


def _encode(text, kind):
    data = text.encode()
    if kind == "zlib":
        data = zlib.compress(data)
    return base64.b64encode(data).decode()


def rebind(code, pairs, depth=0):
    """Replace each (old, new) in code and in every base64 (zlib or plain) literal nested in it."""
    def sub(m):
        lit = m.group(1)
        text, kind = _decode(lit)
        if text is None or depth > 6:
            return m.group(0)
        new = rebind(text, pairs, depth + 1)
        if new == text:
            return m.group(0)
        q = m.group(0)[0]
        return q + _encode(new, kind) + q
    out = B64.sub(sub, code)
    for old, new in pairs:
        out = out.replace(old, new)
    return out


def blobs(code, depth=0):
    """Every decoded text nested in code, outermost first."""
    found = []
    for m in B64.finditer(code):
        text, _ = _decode(m.group(1))
        if text is not None and depth <= 6:
            found.append(text)
            found.extend(blobs(text, depth + 1))
    return found


DIFF = re.compile(r"(?ms)^diff --git .*?(?=^diff --git |\Z)")


def patches(code):
    """Every unified diff carried in code: literal diffs, and patch_b64 members of JSON blobs."""
    out = []
    for text in [code] + blobs(code):
        out.extend(DIFF.findall(text))
        for m in re.finditer(r'"patch_b64":\s*"([A-Za-z0-9+/=]+)"', text):
            try:
                out.append(base64.b64decode(m.group(1)).decode())
            except Exception:
                pass
    seen, uniq = set(), []
    for p in out:
        if p not in seen:
            seen.add(p)
            uniq.append(p)
    return uniq


def apply_check(patch, root):
    if not patch.endswith("\n"):
        patch += "\n"
    p = subprocess.run(["git", "apply", "--check", "-"], input=patch, text=True,
                       capture_output=True, cwd=root)
    return p.returncode == 0, p.stderr.strip()
