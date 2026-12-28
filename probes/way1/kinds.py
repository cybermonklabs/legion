
# The steps of a build that compile or lint something under dispatch/, by target and kind; a log without steps is UNKNOWN.
import re,sys,collections
for f in sys.argv[1:]:
    s=open(f,errors="replace").read(); n=len(re.findall(r"SUBCOMMAND: # ",s))
    found=re.findall(r"SUBCOMMAND: # (//packages/envoy/\S+) \[action '[^\n]*?configuration: (\w+)[^\n]*?mnemonic: (\w+)",s)
    print("==",f,"UNKNOWN: no step printed" if not n else "%d steps in all"%n, re.findall(r"INFO: (Elapsed[^\n]*?s,)",s), re.findall(r"(Executed [^\n]*)",s))
    k=collections.Counter(m for _,_,m in found); print("   all of Envoy:",dict(k))
    c=collections.Counter((t.split("envoy/")[1],m) for t,_,m in found if m.startswith("GoCompile"))
    print("   compiles:",dict(c) or "none")
    c=collections.Counter((t.split("envoy/")[1],m) for t,_,m in found if "dispatch/api:" in t and not m.startswith("GoCompile"))
    print("   other steps of the API package:",{" ".join(a):b for a,b in c.items()})
