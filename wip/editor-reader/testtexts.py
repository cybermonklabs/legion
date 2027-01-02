import json
T=[
("a link definition that nothing uses stays as text",[
"[x]: u","- a\n\n  [x]: u","> [x]: u\n>\n> a","[spec]: https://example.com",
"[https://a.test]: <https://b.test> \"see www.c.test\"","[x]: dispatch://INFRA-1/https://a.test",
"[a\\]b]: https://e.x/a\\_b","[x]: &lt;b&gt;","[x]:\n  /u\\\n  'title'","> - [x]:\n>   /u\n>       'a\n> b'",
"[x]: u\n[y]: v\na","[a]: /u\n[a]: /v\n\n[a]","[r]: /u\n\n[<https://u.test>][r]","[r]: /u\n\n[ ][r]","[r]: /u\n\n[*![a](/i.png)*][r]",
"[x]: a\u00a0b\n\n# h","[x]: /u 'a\f\n\t b\u00a0'",
]),
("a definition that a link or a picture uses leaves no text",[
"[a][r]\n\n[r]: /u 't'","[*a*][r]\n\n[r]: /u","[&#32;][r]\n\n[r]: /u","![a][r]\n\n[r]: /u","[![a][p]][r]\n\n[r]: /u\n[p]: /i.png","> [r]: /u\n\n[a][r]",
]),
("a raw carriage return ends a line",[
"a\rb","a\r\nb","a&#13;b","# a\rb","```\na\rb\n```","`a\rb`","[a](/u 'b\rc')","[x]: u\r[y]: v",
]),
("HTML over two lines in a paragraph or heading keeps no indentation",[
"a <!-- b\n      c --> d","> a *<b\n>     c='>\n>   d'>*e</b>","# a <i b='c'>d</i>\n\na <i\n\tb='c\n d'>e</i>",
]),
("an item is spaced as the blocks beside its definition need",[
"- a [r]\n\n  [r]: /u\n- b","- [r]: /u\n\n  # h [r]","- - a [r]\n\n  [r]: /u","- a [r]\n\n  [r]: /u\n\n  b",
"1. [x]: u\n   b","- # a\n  [x]: u","- [x]: u\n  > a","- a\n  - [r]: /u\n- b [r]","- a\n  1. b\n  2. [r]: /u\n- b [r]","- # a\n  - [r]: /u\n- b [r]",
"- a\n  [^1]: [y]: u\n      b\n\n[^1]","- > [x]: u\n  > b","- a\n  > - [r]: /u\n- b [r]",
"[^1]: - a [r]\n\n      [r]: /u\n    - b","[^1]: - a\n    - b [r]\n\n      [r]: /u","[^1]: - a [r]\n\n      [r]: /u\n    * b",
]),
]
if __name__=="__main__":
    with open("t.jsonl","w") as f:
        for i,(n,ts) in enumerate(T):
            for j,t in enumerate(ts): f.write(json.dumps({"id":f"{i}.{j}","md":t})+"\n")
