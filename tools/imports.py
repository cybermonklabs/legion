"""imports.py <folder>...: each Go import that its file does not use, by the last part of its path or its given name."""
import os, re, sys
bad = 0
for root in sys.argv[1:]:
    for folder, _, files in os.walk(root):
        for name in files:
            if not name.endswith(".go"):
                continue
            path = os.path.join(folder, name)
            text = open(path).read()
            block = re.search(r"^import \((.*?)^\)", text, re.S | re.M)
            if not block:
                continue
            body = text[block.end():]
            for alias, target in re.findall(r'^\t(?:([\w.]+) )?"([^"]+)"$', block.group(1), re.M):
                used = alias or re.sub(r"^v\d+$", target.split("/")[-2] if "/" in target else "", target.split("/")[-1])
                if used not in ("_", ".") and not re.search(r"\b%s\." % re.escape(used), body):
                    bad += 1
                    print(f"{path}: {target}")
sys.exit(bad > 0)
