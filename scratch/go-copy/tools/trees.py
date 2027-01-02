"""trees.py <out.jsonl> <kind>: documents given as trees."""
import json, random, sys
out, kind = sys.argv[1], sys.argv[2]
P = lambda *c: {"type":"paragraph", **({"content":list(c)} if c else {})}
T = lambda s, *m: {"type":"text","text":s, **({"marks":[{"type":x} for x in m]} if m else {})}
H = lambda l, *c: {"type":"heading","attrs":{"level":l},**({"content":list(c)} if c else {})}
HT = lambda v: {"type":"html","attrs":{"value":v}}
BR = {"type":"hardbreak","attrs":{"isInline":False}}
LI = lambda *c, spread=False, checked=None: {"type":"list_item","attrs":{"spread":spread,"checked":checked},"content":list(c)}
UL = lambda *i, spread=False: {"type":"bullet_list","attrs":{"spread":spread},"content":list(i)}
OL = lambda *i, spread=False, order=1: {"type":"ordered_list","attrs":{"order":order,"spread":spread},"content":list(i)}
Q = lambda *c: {"type":"blockquote","content":list(c)}
CODE = {"type":"code_block","attrs":{"language":""},"content":[T("c")]}
HR = {"type":"hr"}
TABLE = {"type":"table","content":[{"type":"table_header_row","content":[{"type":"table_header","content":[P(T("a"))]}]},{"type":"table_row","content":[{"type":"table_cell","content":[P(T("b"))]}]}]}
FN = lambda *c: {"type":"footnote_definition","attrs":{"label":"1"},"content":list(c)}
rows = []
def add(*blocks):
    rows.append({"type":"doc","content":list(blocks)})
if kind == "lists":
    def item(depth):
        """every item: a first paragraph, empty or not, and at most one list below"""
        for first in (P(), P(T("a"))):
            yield LI(first)
            if depth:
                for l in lists(depth-1): yield LI(first, l)
    def lists(depth):
        for i in item(depth):
            yield UL(i)
            yield OL(i)
            if depth < 2: yield OL(i, order=2)
    for l in lists(3):
        add(l)
    for l in lists(2):
        add(P(T("p")), l); add(TABLE, l); add(Q(l)); add(Q(P(T("p")), l)); add(l, P(T("p"))); add(l, l); add(H(1,T("h")), l); add(FN(l))
        add(Q(P(T("p"))), l); add(CODE, l)
        add(UL(LI(P(T("a")), l))); add(UL(LI(P(T("a")), TABLE, l))); add(UL(LI(P(), CODE, l))); add(UL(LI(P(T("x"))), LI(P(), l))); add(UL(LI(P(), l), LI(P(T("x")))));
        add(UL(LI(P(T("a")), Q(l)))); add(UL(LI(P(T("a")), l, P(T("z"))))); add(UL(LI(P(T("a")), l, spread=True))); add(UL(LI(P(), l, CODE))); add(UL(LI(P(), l, P(T("z")), spread=True)))
    for l in lists(1):
        for m in lists(1):
            add(UL(LI(P(), l, m))); add(UL(LI(P(T("a")), l, m))); add(l, m)
if kind == "mixed":
    random.seed(int(sys.argv[3]) if len(sys.argv) > 3 else 1)
    def inline():
        return random.choice([[], [], [], [T("a")], [T("a")], [T("-")], [T("a"),BR,T("b")], [T("a b")], [BR]])
    def block(d, inlist):
        k = random.choice(["p","ul","ul","ul","ol","q","code","hr","table","h","fn"] if d else ["p","p","code","hr","h"])
        if k == "p": return P(*inline())
        if k == "ul": return UL(*[it(d-1) for _ in range(random.choice([1,1,2]))], spread=random.random() < .2)
        if k == "ol": return OL(*[it(d-1) for _ in range(random.choice([1,1,2]))], spread=random.random() < .2, order=random.choice([1,1,2]))
        if k == "q": return Q(*[block(d-1, False) for _ in range(random.choice([1,2]))])
        if k == "code": return CODE
        if k == "hr": return HR
        if k == "table": return TABLE
        if k == "h": return H(random.choice([1,2,3]), *inline())
        return FN(*[block(d-1, False) for _ in range(random.choice([1,2]))])
    def it(d):
        first = P() if random.random() < .6 else P(*inline())
        return LI(first, *[block(d, True) for _ in range(random.choice([0,1,1,2]))], spread=random.random() < .2)
    for _ in range(int(sys.argv[4]) if len(sys.argv) > 4 else 6000):
        add(*[block(4, False) for _ in range(random.choice([1,1,2]))])
if kind == "headings":
    htmls = ["<!-- b\nc -->","<!-- b\n\tc -->","<!-- b\n  c -->","<!--\n-->","<!-- b\n- c -->","<!-- b\n> c -->","<!-- b\n# c -->","<!-- b\n=== -->","<!-- b\n---\n-->","<a\nhref=\"x\">","<!-- b\n\nc -->","<!-- b -->","<b>","<!-- b\n``` -->","<!-- b\n1. c -->","<!-- b\n| a |\n| - | -->","<!-- b\n -->","<!-- b \nc -->","<!-- b  \n c-->","<!-- b\n<div>\n-->","<!-- b\n* * *\n-->"]
    codes = ["a\nb","a\n b","a\n# b","a\n- b","``a\nb","\na","a\n","a\n---\nb"]
    pieces = []
    for h in htmls:
        pieces += [[HT(h)],[T("a "),HT(h)],[HT(h),T(" d")],[T("a "),HT(h),T(" d")],[T("a"),BR,HT(h)],[HT(h),BR,T("b")],[T("a "),HT(h),HT(h)],[T("a ","strong"),HT(h)]]
    for c in codes:
        pieces += [[T(c,"inlineCode")],[T("a "),T(c,"inlineCode")],[T(c,"inlineCode"),T(" d")],[T(c,"inlineCode"),BR,T("d")],[T("a "),T(c,"inlineCode"),HT("<!-- b\nc -->")]]
    for p in pieces:
        for level in (1,2,3,6):
            h = H(level,*p)
            add(h); add(P(T("p")),h); add(Q(h)); add(UL(LI(P(),h))); add(UL(LI(P(T("x")),h))); add(UL(LI(P(T("x")),TABLE,h))); add(TABLE,h); add(FN(h)); add(h,P(T("q"))); add(Q(UL(LI(P(),h)))); add(UL(LI(P(T("x")),UL(LI(P(),h)))))
            add(h,h); add(Q(P(T("x"))),h)
if kind == "codes":
    import itertools
    atoms = ["`","``","```","````","b"," ","\n","\t","-","<!--","~~~","\n\n"]
    values = set()
    for n in (1,2,3,4):
        for c in itertools.product(atoms[:7] if n == 4 else atoms, repeat=n): values.add("".join(c))
    values = sorted(v for v in values if "\n" in v or "`" in v)
    random.seed(2)
    for v in values:
        code = T(v,"inlineCode")
        add(P(code))
        k = random.randrange(8)
        add([P(T("x "),code),P(code,T(" x")),Q(P(code)),UL(LI(P(code))),P(T("a"),BR,code),H(1,code),P({"type":"text","text":v,"marks":[{"type":"strong"},{"type":"inlineCode"}]}),P(T(v,"inlineCode"),{"type":"text","text":"y","marks":[{"type":"strong"},{"type":"inlineCode"}]})][k])
with open(out,"w") as f:
    for i, d in enumerate(rows): f.write(json.dumps({"id":f"{kind}-{i}","md":"","doc":d})+"\n")
print(len(rows))
