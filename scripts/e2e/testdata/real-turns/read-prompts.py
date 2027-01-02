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
        role = next((row.partition(b"=")[2] for row in (process / "environ").read_bytes().split(b"\0")
                     if row.startswith(b"LEGION_ROLE=")), b"")
        if role not in roles or not any(b"omp" in Path(item.decode(errors="replace")).name.encode() for item in argv[:2]):
            continue
        path = Path(argv[argv.index(b"--append-system-prompt") + 1].decode())
        if not path.is_absolute():
            continue
        prompt = (process / "root" / path.relative_to("/")).read_text()
        files.setdefault(role.decode(), []).append({"pid": int(process.name), "text": prompt})
    except (OSError, UnicodeError, IndexError):
        continue
print(json.dumps(files))
