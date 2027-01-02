import sys
path, routes = sys.argv[1], sys.argv[2:]
text = open(path).read()
for route in routes:
    quoted = f'"{route}"'
    if text.count(quoted) != 1: sys.exit(f"{path} names {route} {text.count(quoted)} times")
    for form in (quoted + ", ", ", " + quoted, "\t\t" + quoted + ",\n", quoted):
        if form in text:
            text = text.replace(form, ""); break
open(path, "w").write(text.replace(", Served: []string{}", ""))
