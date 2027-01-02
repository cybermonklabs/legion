import sys,re
reads, tests, build = sys.argv[1:4]
ns={}; exec(open(reads).read(), ns)
wide=ns["WEB_WIDE_READS"]
b=open(build).read()
excl=set()
for n in ["_INBOX_TESTS","_INBOX_SEND_TESTS","_SIGN_OUT_TEST","_TREE_LINES_PERSON_TEST","_TREE_ROW_EDITS_TEST","_TREE_ROW_EDITS_2_TEST","_TREE_FIRST_PAINT_TEST"]:
    m=re.search(r'(?ms)^'+n+r' = (\[.*?^\]|"[^"]*")',b); excl|=set(re.findall(r'"([^"]+)"',m.group(1)))
dirs=set()
for l in open(tests):
    f=l.strip().removeprefix("packages/dispatch/")
    if f in excl or f in wide: continue
    dirs.add(f.rpartition("/")[0])
out=["bun_test_web_inbox","bun_test_web_inbox_send","bun_test_web_tree_first_paint","bun_test_web_tree_lines_person","bun_test_web_tree_row_edits","bun_test_web_tree_row_edits_2","bun_test_web_sign_out","bun_test_web_wide"]
for d in sorted(dirs): out.append("bun_test_web_main_"+("root" if d=="web/src" else d.removeprefix("web/src/").replace("/","_")))
for o in out: print("//packages/dispatch:"+o)
