import sys,os
src,dst=sys.argv[1:3]
s=open(src).read()
old="\t\t\tif (trim) return this.#moveSpaces(element, onPush);\n"
assert s.count(old)==1
s=s.replace(old,"\t\t\tif (trim && !KEEPS_EDGE_SPACES.has(element.type)) return this.#moveSpaces(element, onPush);\n")
a="var SerializerState = class extends Stack {\n"
assert s.count(a)==1
s=s.replace(a,'var KEEPS_EDGE_SPACES = new Set(["strong", "emphasis", "delete", "link"]);\n'+a)
t=dst+".new"; open(t,"w").write(s); os.replace(t,dst)
