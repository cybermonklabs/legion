import json
from pathlib import Path


roles = {b"implementer", b"tester", b"reviewer", b"merger"}
files = {}
for process in Path("/proc").iterdir():
    if not process.name.isdecimal():
        continue
    try:
        argv = (process / "cmdline").read_bytes().split(b"\0")
        if b"--append-system-prompt" not in argv:
            continue
        if not any("omp" in Path(item.decode(errors="replace")).name for item in argv[:2]):
            continue
        path = Path(argv[argv.index(b"--append-system-prompt") + 1].decode())
        try:
            role_env = (process / "environ").read_bytes().split(b"\0")
        except OSError:
            role_env = []
        role = next((row.partition(b"=")[2] for row in role_env if row.startswith(b"LEGION_ROLE=")), b"")
        if role not in roles:
            possible = roles.intersection(part.encode() for part in path.parts)
            if len(possible) != 1:
                continue
            role, = possible
        if path.is_absolute():
            prompt = (process / "root" / path.relative_to("/")).read_text()
        else:
            prompt = (process / "cwd" / path).read_text()
        files.setdefault(role.decode(), []).append({"pid": int(process.name), "file": str(path), "text": prompt})
    except (OSError, UnicodeError, IndexError):
        continue
print(json.dumps(files))
