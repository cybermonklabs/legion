"""gosrc.py <git dir> <commit> <out dir>: the non-test Go files that pmdoc builds from, and a program that asks it"""
import subprocess,sys,re,os
G,C,D=sys.argv[1:4]; R="packages/envoy"; M="github.com/sjawhar/envoy/"
git=lambda *a:subprocess.run(["git","-C",G,*a],capture_output=True,check=True).stdout
def put(p,b): q=os.path.join(D,p); os.makedirs(os.path.dirname(q),exist_ok=True); open(q,"wb").write(b)
for f in("go.mod","go.sum"): put(f"{R}/{f}",git("show",f"{C}:{R}/{f}"))
seen=set(); todo=["internal/dispatch/pmdoc"]
while todo:
    d=todo.pop()
    if d in seen: continue
    seen.add(d)
    for n in git("ls-tree","--name-only",C,f"{R}/{d}/").decode().split("\n"):
        if not n.endswith(".go") or n.endswith("_test.go"): continue
        b=git("show",f"{C}:{n}"); put(n,b); t=b.decode()
        todo+=re.findall(r'"'+re.escape(M)+r'([^"]+)"',t)
        for e in re.findall(r'^//go:embed (.+)$',t,re.M):
            for pat in e.split():
                for f in git("ls-tree","-r","--name-only",C,f"{R}/{d}/"+pat.split("*")[0].rstrip("/")).decode().split(): put(f,git("show",f"{C}:{f}"))
put(f"{R}/internal/dispatch/pmdoc/zzask/main.go",b'''package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func main() {
	in := bufio.NewReaderSize(os.Stdin, 1<<20)
	dec := json.NewDecoder(in)
	out := bufio.NewWriter(os.Stdout)
	defer out.Flush()
	for dec.More() {
		row := map[string]any{}
		if err := dec.Decode(&row); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		row["gewerr"], row["gewwriteerr"] = "", ""
		if _, err := pmdoc.ParseForWrite(row["w"].(string), nil); err != nil {
			row["gewwriteerr"] = err.Error()
		}
		line, _ := json.Marshal(row)
		out.Write(append(line, '\\n'))
	}
}
''')
print(len(seen),"packages",sorted(seen))
