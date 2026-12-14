import base64,json,pathlib,re,subprocess,sys,os
os.set_blocking(1,True)
os.set_blocking(2,True)
spec=json.loads('{"head": "4ed8ccb490d1a9a6a269c880cbc9f058187ea1fe", "combined": "ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2RhZW1vbi9pbnRlcm5hbC9yZWNvcmQvcGxhbi5nbyBiL3BhY2thZ2VzL2RhZW1vbi9pbnRlcm5hbC9yZWNvcmQvcGxhbi5nbwotLS0gYS9wYWNrYWdlcy9kYWVtb24vaW50ZXJuYWwvcmVjb3JkL3BsYW4uZ28KKysrIGIvcGFja2FnZXMvZGFlbW9uL2ludGVybmFsL3JlY29yZC9wbGFuLmdvCkBAIC0zNDYsNyArMzQ2LDcgQEAKIC8vIGJyYW5jaCByZWFkcyBpdCBoZXJlLgogZnVuYyAodCBQbGFuVGFzaykgQnJhbmNoT2YoaXNzdWVLZXkgc3RyaW5nKSBzdHJpbmcgewogCWlmIHQuQnJhbmNoID09ICIiIHsKLQkJcmV0dXJuIGNsYWltLklzc3VlQnJhbmNoKGlzc3VlS2V5KQorCQlyZXR1cm4gY2xhaW0uVGFza0JyYW5jaChpc3N1ZUtleSwgImRlZmF1bHQiKQogCX0KIAlyZXR1cm4gdC5CcmFuY2gKIH0KZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2RhZW1vbi9pbnRlcm5hbC9kYWVtb24vdGFza3Nfb25lX3Rhc2tfcmVsZWFzZV90ZXN0LmdvIGIvcGFja2FnZXMvZGFlbW9uL2ludGVybmFsL2RhZW1vbi90YXNrc19vbmVfdGFza19yZWxlYXNlX3Rlc3QuZ28KLS0tIGEvcGFja2FnZXMvZGFlbW9uL2ludGVybmFsL2RhZW1vbi90YXNrc19vbmVfdGFza19yZWxlYXNlX3Rlc3QuZ28KKysrIGIvcGFja2FnZXMvZGFlbW9uL2ludGVybmFsL2RhZW1vbi90YXNrc19vbmVfdGFza19yZWxlYXNlX3Rlc3QuZ28KQEAgLTQyLDcgKzQyLDEyIEBACiAvLyB3aGljaCB0aGVuIG5hbWVzIHRoYXQgYnJhbmNoLgogZnVuYyBUZXN0QW5Jc3N1ZVRoYXRSdW5zQXRUaGVSZWxlYXNlS2VlcHNJdHNXb3JraW5nQ29weSh0ICp0ZXN0aW5nLlQpIHsKIAl0LlBhcmFsbGVsKCkKLQlyIDo9IG5ld0xlZnRJc3N1ZVJpZyh0LCBkZWZhdWx0U3RlcHNBdFRlc3RpbmcpCisJciA6PSBzZWVkTGVmdElzc3VlUmlnKHQsIG5ld0xpdmVQcm9vZk9uKHQsIHdvcmtmbG93TkFUUyh0KSksIHN0YXJ0U2NyYXRjaERpc3BhdGNoT24odCwgc2NyYXRjaERpc3BhdGNoT3B0aW9uc3t9KSwgZGVmYXVsdFN0ZXBzQXRUZXN0aW5nKQorCS8vIFRoZSBjb250cm9sJ3Mgd3JvbmcgYnJhbmNoIGV4aXN0cyBzbyBhZG9wdGlvbiBjYW5ub3QgbWFzayB0aGUgcmV2aWV3ZXIgYXNzZXJ0aW9uLgorCXIuaHViKHIubGVmdC50YXNrLCBodHRwLk1ldGhvZFBvc3QsICIvcmVwb3MvIitsaXZlUmVwbysiL2dpdC9yZWZzIiwgbWFwW3N0cmluZ11zdHJpbmd7CisJCSJyZWYiOiAicmVmcy9oZWFkcy8iICsgY2xhaW0uVGFza0JyYW5jaChyLmtleSwgImRlZmF1bHQiKSwgInNoYSI6IHIucmVwby5IZWFkKHQsIGNsYWltLklzc3VlQnJhbmNoKHIua2V5KSksCisJfSwgaHR0cC5TdGF0dXNDcmVhdGVkLCBuaWwpCisJci5ib290KCkKIAl0ZXN0ZXIsIHRlc3QgOj0gci5uZXh0U3RlcCgidGhlIHRlc3RlcidzIHN0ZXAgdGhhdCAiICsgci5rZXkgKyAiIHN0b29kIGF0IikKIAlpZiB0ZXN0LnBoYXNlICE9IHN0cmluZyhwaGFzZS5UZXN0aW5nKSB8fCB0ZXN0LnBsYWNlICE9IDIgfHwgdGVzdGVyLnRva2VuICE9IHIudG9rZW4oY2xhaW0uUm9sZVRlc3RlcikgewogCQl0LkZhdGFsZigidGhlIGZpcnN0IHN0ZXAgJXMgd2FzIGdpdmVuIGFmdGVyIHRoZSBib290IGlzICVzIHN0ZXAgJWQgYnkgJXMsIHdhbnQgaXRzIHRlc3RlcidzIHN0ZXAgMiwgd2hpY2ggdGhlIHJlbGVhc2UgYmVmb3JlIGxlZnQgaXQgYXQiLAo=", "fixture": "ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2RhZW1vbi9pbnRlcm5hbC9kYWVtb24vdGFza3Nfb25lX3Rhc2tfcmVsZWFzZV90ZXN0LmdvIGIvcGFja2FnZXMvZGFlbW9uL2ludGVybmFsL2RhZW1vbi90YXNrc19vbmVfdGFza19yZWxlYXNlX3Rlc3QuZ28KLS0tIGEvcGFja2FnZXMvZGFlbW9uL2ludGVybmFsL2RhZW1vbi90YXNrc19vbmVfdGFza19yZWxlYXNlX3Rlc3QuZ28KKysrIGIvcGFja2FnZXMvZGFlbW9uL2ludGVybmFsL2RhZW1vbi90YXNrc19vbmVfdGFza19yZWxlYXNlX3Rlc3QuZ28KQEAgLTQyLDcgKzQyLDEyIEBACiAvLyB3aGljaCB0aGVuIG5hbWVzIHRoYXQgYnJhbmNoLgogZnVuYyBUZXN0QW5Jc3N1ZVRoYXRSdW5zQXRUaGVSZWxlYXNlS2VlcHNJdHNXb3JraW5nQ29weSh0ICp0ZXN0aW5nLlQpIHsKIAl0LlBhcmFsbGVsKCkKLQlyIDo9IG5ld0xlZnRJc3N1ZVJpZyh0LCBkZWZhdWx0U3RlcHNBdFRlc3RpbmcpCisJciA6PSBzZWVkTGVmdElzc3VlUmlnKHQsIG5ld0xpdmVQcm9vZk9uKHQsIHdvcmtmbG93TkFUUyh0KSksIHN0YXJ0U2NyYXRjaERpc3BhdGNoT24odCwgc2NyYXRjaERpc3BhdGNoT3B0aW9uc3t9KSwgZGVmYXVsdFN0ZXBzQXRUZXN0aW5nKQorCS8vIFRoZSBjb250cm9sJ3Mgd3JvbmcgYnJhbmNoIGV4aXN0cyBzbyBhZG9wdGlvbiBjYW5ub3QgbWFzayB0aGUgcmV2aWV3ZXIgYXNzZXJ0aW9uLgorCXIuaHViKHIubGVmdC50YXNrLCBodHRwLk1ldGhvZFBvc3QsICIvcmVwb3MvIitsaXZlUmVwbysiL2dpdC9yZWZzIiwgbWFwW3N0cmluZ11zdHJpbmd7CisJCSJyZWYiOiAicmVmcy9oZWFkcy8iICsgY2xhaW0uVGFza0JyYW5jaChyLmtleSwgImRlZmF1bHQiKSwgInNoYSI6IHIucmVwby5IZWFkKHQsIGNsYWltLklzc3VlQnJhbmNoKHIua2V5KSksCisJfSwgaHR0cC5TdGF0dXNDcmVhdGVkLCBuaWwpCisJci5ib290KCkKIAl0ZXN0ZXIsIHRlc3QgOj0gci5uZXh0U3RlcCgidGhlIHRlc3RlcidzIHN0ZXAgdGhhdCAiICsgci5rZXkgKyAiIHN0b29kIGF0IikKIAlpZiB0ZXN0LnBoYXNlICE9IHN0cmluZyhwaGFzZS5UZXN0aW5nKSB8fCB0ZXN0LnBsYWNlICE9IDIgfHwgdGVzdGVyLnRva2VuICE9IHIudG9rZW4oY2xhaW0uUm9sZVRlc3RlcikgewogCQl0LkZhdGFsZigidGhlIGZpcnN0IHN0ZXAgJXMgd2FzIGdpdmVuIGFmdGVyIHRoZSBib290IGlzICVzIHN0ZXAgJWQgYnkgJXMsIHdhbnQgaXRzIHRlc3RlcidzIHN0ZXAgMiwgd2hpY2ggdGhlIHJlbGVhc2UgYmVmb3JlIGxlZnQgaXQgYXQiLAo="}')
out=pathlib.Path('/work/artifacts/release-seeded-h4')
out.mkdir(parents=True,exist_ok=True)
cmd=['go','-C','packages/daemon','test','-p=1','-count=1','-v','-timeout','30m','-run','^TestAnIssueThatRunsAtTheReleaseKeepsItsWorkingCopy$','./internal/daemon/']
target='TestAnIssueThatRunsAtTheReleaseKeepsItsWorkingCopy'
head=subprocess.check_output(['git','rev-parse','HEAD'],text=True).strip()
tree=subprocess.check_output(['git','rev-parse','HEAD^{tree}'],text=True).strip()
if head!=spec['head'] or tree!='53cbc1c28a9831f01e3cfe4669abfc4c2ba52dc6' or subprocess.check_output(['git','status','--porcelain'],text=True).strip():
    raise ValueError('wrong or dirty source')
print('SOURCE',head,'TREE',tree,flush=True)
unmodified=subprocess.run(cmd,capture_output=True,text=True)
unmodified_text=unmodified.stdout+'\n'+unmodified.stderr
(out/'unmodified-positive.out').write_text(unmodified_text)
(out/'unmodified-positive.process.json').write_text(json.dumps({'exit':unmodified.returncode})+'\n')
if unmodified.returncode!=0 or not re.search(r'^--- PASS: '+re.escape(target)+r' ',unmodified_text,re.M) or re.search(r'--- SKIP:|\[build failed\]|\[setup failed\]',unmodified_text):
    raise ValueError('unmodified positive failed')
print('UNMODIFIED-POSITIVE',head,'exit',unmodified.returncode,flush=True)
for label,key,negative in [('seeded-global-branch-control','combined',True),('extra-ref-only-positive','fixture',False)]:
    patch=out/(label+'.patch')
    patch.write_bytes(base64.b64decode(spec[key]))
    subprocess.run(['git','diff','--exit-code'],check=True)
    subprocess.run(['git','apply',str(patch)],check=True)
    try:
        p=subprocess.run(cmd,capture_output=True,text=True)
        text=(p.stdout or '')+'\n'+(p.stderr or '')
        (out/(label+'.out')).write_text(text)
        (out/(label+'.process.json')).write_text(json.dumps({'exit':p.returncode})+'\n')
    finally:
        subprocess.run(['git','apply','-R',str(patch)],check=True)
        subprocess.run(['git','diff','--exit-code'],check=True)
    invalid=bool(re.search(r'--- SKIP:|^panic:|\[build failed\]|\[setup failed\]|\[no test files\]',text,re.M))
    if negative:
        required=['the task this release composed for the reviewer of','names the working copy legion/','.default','want the issue\'s own']
        failures=re.findall(r'^\s*--- FAIL: (\S+)',text,re.M)
        valid=p.returncode!=0 and not invalid and target in failures and all(x in text for x in required)
        print('NEGATIVE',label,'exit',p.returncode,'prescribed-reviewer-assertion',valid,flush=True)
        for line in text.splitlines():
            if 'the task this release composed for the reviewer of' in line:
                print('REVIEWER-ASSERTION',line.strip(),flush=True)
    else:
        runs=len(re.findall(r'^=== RUN\s+'+re.escape(target)+r'\s*$',text,re.M))
        passes=len(re.findall(r'^--- PASS: '+re.escape(target)+r' ',text,re.M))
        valid=p.returncode==0 and not invalid and runs==1 and passes==1
        print('POSITIVE',label,'exit',p.returncode,'runs',runs,'passes',passes,'valid',valid,flush=True)
    if not valid:
        print(text,flush=True)
        raise SystemExit(1)
print('SEEDED-CONTROL-AND-FIXTURE-POSITIVE-PASS',spec['head'],flush=True)
