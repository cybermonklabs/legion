import sys
p = "packages/envoy/internal/dispatch/deliveryrank/affected.go"
v = sys.argv[1]
head = "\tif len(seeds) == 0 {\n\t\treturn Projects{}, nil\n\t}\n\tissues := make([]string, len(seeds))\n"
extra = {
    "none": "",
    "whole": "\tvar zz int\n\tif err := q.QueryRow(ctx, `select count(title) from issues`).Scan(&zz); err != nil {\n\t\treturn Projects{}, err\n\t}\n",
    "order": "\tvar zz int\n\tif err := q.QueryRow(ctx, `select count(title) from issues where project_key = split_part($1::text, '-', 1)`, seeds[0].Issue).Scan(&zz); err != nil {\n\t\treturn Projects{}, err\n\t}\n",
}[v]
s = open(p).read()
if s.count(head) != 1:
    sys.exit(f"ZZEDIT {s.count(head)} places")
open(p, "w").write(s.replace(head, head.replace("\tissues :=", extra + "\tissues :=")))
print("ZZEDIT", v)
