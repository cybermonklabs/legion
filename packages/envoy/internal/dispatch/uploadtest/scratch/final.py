import json,sys
def doc(*b): return "\n\n".join(b)+"\n"
A,B,C,X,Y,Z="First before.","Second before.","Third before.","Third after.","Second after.","First after."
def around(*b): return doc(A,B,C,*b,X,Y,Z)
def call(i,w,colons=":::",close=True,kind="note"):
    return f'{colons}callout{{#{i} kind="{kind}" title="T"}}\n{w}'+(f"\n{colons}" if close else "")
TABLE="| Name | Count |\n| --- | --- |\n| one | 1 |\n| two | 2 |\n| three | 3 |\n| four | 4 |\n| five | 5 |"
def table(old,new):
    assert old in TABLE; return around(TABLE.replace(old,new))
CODE="```go\na := 1\nb := 2\n```"
LISTS=["- a","* b","- c","* d","- e","* f"]
M=around("Middle."); T=around(TABLE); K=around(CODE); O=around(call("c1","Inside.\n\nMore inside."))
N=lambda *b: doc("Named[^n].",A,B,C,*b)
FRONT="---\ntitle: x\n---\n\n"
cases=[
 ("list: the first of chained lists goes", doc(*LISTS,Z), doc(*LISTS[1:],Z)),
 ("list: the first of chained numbered lists goes", doc("1. a","1) b","1. c","1) d","1. e",Z), doc("1) b","1. c","1) d","1. e",Z)),
 ("list: the first of chained lists becomes a paragraph", doc(*LISTS,Z), doc("Words.",*LISTS[1:],Z)),
 ("list: words change in the third of chained lists", doc(*LISTS,Z), doc("- a","* b","- changed","* d","- e","* f",Z)),
 ("list: words change in the first of chained lists", doc(*LISTS,Z), doc("- changed",*LISTS[1:],Z)),
 ("list: the first of chained lists gets an item", doc(*LISTS,Z), doc("- a\n- more",*LISTS[1:],Z)),
 ("list: a chained list comes before two others", doc(A,B,"- b","* c","- d",Z), doc(A,B,"- a","* b","- c","* d",Z)),
 ("list: a paragraph goes into the item above it", doc(A,B,"- a\n- b","Middle.",X,Y), doc(A,B,"- a\n- b","  Middle.",X,Y)),

 ("table: the heading gets a column", T, table("| Name | Count |\n| --- | --- |","| Name | Count | Note |\n| --- | --- | --- |")),
 ("table: the line under the heading changes", T, table("| --- | --- |","| --- | ---: |")),
 ("table: the heading goes", T, table("| Name | Count |\n","")),
 ("table: the line under the heading goes", T, table("| --- | --- |\n","")),
 ("table: a row becomes an empty line", T, table("| three | 3 |\n","\n")),
 ("table: a row becomes a heading", T, table("| three | 3 |","# Three")),
 ("table: a row becomes a list item", T, table("| three | 3 |","- three")),
 ("table: a row opens a fence", T, table("| three | 3 |","```")),
 ("table: a row has a cell too many", T, table("| three | 3 |","| three | 3 | x |")),
 ("table: a cell changes", T, table("| three | 3 |","| three | 33 |")),
 ("table: words change in the heading", T, table("| Name |","| Title |")),
 ("table: a row is added", T, table("| three | 3 |","| three | 3 |\n| more | 9 |")),
 ("table: a row goes", T, table("| three | 3 |\n","")),
 ("table: the last row goes", T, table("\n| five | 5 |","")),
 ("table: a row without its pipes", T, table("| three | 3 |","three")),
 ("table: words change in the block before it", around(CODE,TABLE), around(CODE.replace("a := 1","a := 3"),TABLE)),

 ("fence: it opens and does not close", M, around("```\nMiddle.")),
 ("fence: it opens before another fence", doc(A,B,"Middle.",X,Y,CODE,Z), doc(A,B,"```\nMiddle.",X,Y,CODE,Z)),
 ("fence: its last line goes", K, around(CODE[:-4])),
 ("fence: its first line goes", K, around(CODE.split("\n",1)[1])),
 ("fence: its first line gets longer", K, around("`"+CODE)),
 ("fence: it opens and closes", M, around("```\nMiddle.\n```")),
 ("fence: a line of code changes", K, around(CODE.replace("a := 1","a := 3"))),
 ("fence: it ends with the list item that holds it", around("- a\n- b"), around("- a\n  ```\n- b")),
 ("fence: it ends with the typed block that holds it", around(call("c1","Inside.")), around(call("c1","```\nInside."))),

 ("html: a comment opens a block and does not close", M, around("<!-- Middle.")),
 ("html: a comment opens inside a line and does not close", M, around("Mid <!-- dle.")),
 ("html: a tag inside a line", M, around("Mid<b>dle</b>.")),

 ("footnote: its definition goes", N("[^n]: Note.",Z), N(Z)),
 ("footnote: its definition comes", N(Z), N("[^n]: Note.",Z)),
 ("footnote: its definition gets another name", N("[^n]: Note.",Z), N("[^m]: Note.",Z)),
 ("footnote: its definition becomes code", N("[^n]: Note.",Z), N("```\n[^n]: Note.\n```",Z)),
 ("footnote: an open fence takes its definition in", N("Middle.",X,Y,"[^n]: Note.",Z), N("```\nMiddle.",X,Y,"[^n]: Note.",Z)),
 ("footnote: a new mark names a far definition", N("Middle.",X,Y,"[^n]: Note."), N("Middle[^n].",X,Y,"[^n]: Note.")),
 ("footnote: words change beside a mark", N("[^n]: Note.",Z), N("[^n]: Note.",Z).replace("Named","Changed")),
 ("footnote: words change in its definition", N("[^n]: Note.",Z), N("[^n]: Changed.",Z)),
 ("footnote: one of two definitions goes", doc("[^n]: First.",A,B,C,"Named[^n].",X,Y,"[^n]: Note."), doc(A,B,C,"Named[^n].",X,Y,"[^n]: Note.")),
 ("footnote: its definition moves", doc("Named[^n].",A,"[^n]: Note.",B,C,X,Y,Z), doc("Named[^n].",A,B,C,X,Y,"[^n]: Note.",Z)),
 ("footnote: a mark goes", N("Middle[^n].",X,Y,"[^n]: Note."), N("Middle.",X,Y,"[^n]: Note.")),

 ("footnote: words come that only look like a mark", N("Middle.",X,Y,"[^n]: Note."), N("Middle\\[^n].",X,Y,"[^n]: Note.")),
 ("footnote: its definition goes, and words that only look like a mark stay", N("Middle\\[^n].",X,Y,"[^n]: Note.",Z), N("Middle\\[^n].",X,Y,Z)),

 ("link: a definition names stored words in brackets", doc("See [x].",A,B,C,Z), doc("See [x].",A,B,C,"[x]: https://example.com/x",Z)),
 ("link: a definition in a quote names stored words in brackets", doc("See [x].",A,B,C,"> Quoted.",Z), doc("See [x].",A,B,C,"> Quoted.\n>\n> [x]: https://example.com/x",Z)),
 ("link: a mark and its definition come far apart", doc("See it.",A,B,C,X,Z), doc("See [it][x].",A,B,C,X,"[x]: https://example.com/x",Z)),
 ("link: a definition that nothing names", doc("See it.",A,B,C,X,Z), doc("See it.",A,B,C,X,"[x]: https://example.com/x",Z)),
 ("link: an address inside a line changes", doc("See [it](https://example.com/x).",A,B,C,Z), doc("See [it](https://example.com/y).",A,B,C,Z)),

 ("typed block: its last line goes before another one", doc(A,B,call("c1","Inside."),X,Y,call("c2","Second."),Z), doc(A,B,call("c1","Inside.",close=False),X,Y,call("c2","Second."),Z)),
 ("typed block: its last line moves", doc(A,call("c1","Inside."),B,C,X,Y,Z), doc(A,call("c1","Inside.",close=False),B,C,X,Y,":::",Z)),
 ("typed block: its last line goes", O, O.replace("inside.\n:::","inside.")),
 ("typed block: its first line gets a colon more", O, O.replace(":::callout","::::callout")),
 ("typed block: both its lines get a colon more", O, O.replace(":::","::::")),
 ("typed block: its first line goes", O, O.replace(':::callout{#c1 kind="note" title="T"}\n',"")),
 ("typed block: it closes early", O, O.replace("Inside.","Inside.\n:::")),
 ("typed block: another one comes into it", O, O.replace("Inside.",call("c2","Nested."))),
 ("typed block: it comes", M, around(call("c1","Middle."))),
 ("typed block: an attribute changes", O, O.replace('"note"','"warning"')),
 ("typed block: words change in it", O, O.replace("Inside.","Changed.")),

 ("id: a typed block takes the id of a far one", doc(call("c1","Inside."),A,B,C,X,Z), doc(call("c1","Inside."),A,B,C,call("c1","Second."),X,Z)),
 ("id: two new typed blocks have one id", doc(A,B,C,X,Y,Z), doc(A,call("c1","Inside."),B,C,X,Y,call("c1","Second."),Z)),
 ("id: a typed block has an id of its own", doc(call("c1","Inside."),A,B,C,X,Z), doc(call("c1","Inside."),A,B,C,call("c2","Second."),X,Z)),
 ("id: a typed block moves with its id", doc(call("c1","Inside."),A,B,C,X,Y,Z), doc(A,B,C,X,Y,call("c1","Inside."),Z)),
 ("id: two typed blocks change their ids", doc(call("c1","Inside."),A,B,C,X,call("c2","Second."),Z), doc(call("c2","Inside."),A,B,C,X,call("c1","Second."),Z)),

 ("refusal: it names a line", M, around("[][x]","[x]: https://example.com/x")),
 ("refusal: an attribute has a value that it cannot have", O, O.replace('"note"','"loud"')),

 ("front matter: a list in a text that opens with one ---", doc("---",A,B,"Middle.",X,Y), doc("---",A,B,"- Middle.",X,Y)),
 ("front matter: a --- opens a text that holds a list", doc(A,B,C,"- Middle.",X,Y), doc("---",A,B,C,"- Middle.",X,Y)),
 ("front matter: its last line goes before a list", FRONT+doc(A,B,C,"- Middle.",X,Y), FRONT[:-5]+"\n"+doc(A,B,C,"- Middle.",X,Y)),
 ("front matter: a second --- ends it", doc("---",A,B,"Middle.",X,Y), doc("---",A,B,"---",X,Y)),
 ("front matter: a --- becomes the first block of a text with a list", doc(A,"---",B,C,"- Middle.",X,Y), "\n"+doc("---",B,C,"- Middle.",X,Y)),
 ("front matter: the only list goes from a text that opens with ***", doc("***",A,B,"- Middle.",X,Y), doc("***",A,B,"Middle.",X,Y)),
 ("front matter: one of two lists goes from a text that opens with ***", doc("***",A,B,"- Middle.",X,Y,"- More."), doc("***",A,B,"Middle.",X,Y,"- More.")),
 ("front matter: a block comes before the *** that opens a text", doc("***",A,B,C,"- Middle.",X,Y), doc("Words.","***",A,B,C,"- Middle.",X,Y)),
 ("front matter: a --- stays the second block", doc(A,"---",B,C,"- Middle.",X,Y), doc("Words.","---",B,C,"- Middle.",X,Y)),
 ("front matter: a list comes after a --- in the middle", doc(A,B,"---","Middle.",X,Y), doc(A,B,"---","- Middle.",X,Y)),
 ("front matter: words change after a --- in the middle", doc(A,B,"---","Middle.",X,Y), doc(A,B,"---","Changed.",X,Y)),
 ("front matter: it comes", doc(A,B,"- Middle.",X,Y), FRONT+doc(A,B,"- Middle.",X,Y)),
 ("front matter: a value changes", FRONT+doc(A,B,C,X), FRONT.replace("x","y")+doc(A,B,C,X)),
 ("front matter: a paragraph comes before it", FRONT+doc(A,B,C,X), doc("Words.")+"\n"+FRONT+doc(A,B,C,X)),

 ("paragraph: words change", M, around("Changed.")),
 ("paragraph: it joins the one before it", M, doc(A,B,C+"\nMiddle.",X,Y,Z)),
 ("paragraph: a line under it makes it a heading", M, around("Middle.\n===")),
 ("text: it starts with a byte order mark", M, "\ufeff"+M),
 ("text: its line ends are CRLF", M, around("Changed.").replace("\n","\r\n")),
 ("text: its last line has no end", M, M[:-1]),
]
json.dump([{"name":n,"stored":s,"uploaded":u} for n,s,u in cases],open(sys.argv[1],"w"),ensure_ascii=False)
print(len(cases), len({c[0] for c in cases}))
