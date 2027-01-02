"""docs_words.py <built page.html> <spec text>: each sentence of S7 (c) must stand in the built page."""
import html, re, sys
from html.parser import HTMLParser
class P(HTMLParser):
    def __init__(s): super().__init__(); s.out=[]; s.skip=0
    def handle_starttag(s,t,a): s.skip+=t in("script","style"); s.out.append(" " if t in("p","li","h1","h2","h3","br","div") else "")
    def handle_endtag(s,t): s.skip-=t in("script","style")
    def handle_data(s,d):
        if not s.skip: s.out.append(d)
n=lambda t: re.sub(r"\s+"," ",t.replace("\u2019","'").replace("\u2018","'").replace("\u201c",'"').replace("\u201d",'"').replace("`","").replace("\u2011","-")).strip()
p=P(); p.feed(open(sys.argv[1],encoding="utf8").read()); page=n("".join(p.out))
spec=open(sys.argv[2],encoding="utf8").read(); i=spec.index("It opens a page of the documentation with these sentences:"); m=re.search(r'"(A private project is hidden.*?)"\n',spec[i:],re.S)
bad=0
for s in re.split(r"(?<=[.])\s+(?=[A-Z])",n(m.group(1))):
    ok=s in page; bad+=not ok; print("GOOD" if ok else "BAD ",s)
print("SENTENCES",bad,"missing"); sys.exit(1 if bad else 0)
