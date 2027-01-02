import subprocess,sys
G='/legion/repos/github.com/cybermonklabs/legion/.git'; b=sys.argv[1]
def show(p): return subprocess.run(['git','-C',G,'show',f'{b}:{p}'],capture_output=True,check=True,text=True).stdout
W='/legion/scratch/tmp/r8402/wip/'
def one(s,k):
    assert s.count(k)==1,(k,s.count(k)); return s.index(k)
s=show('packages/envoy/cmd/dispatch/subcommands.go'); k='	{name: "versions", run: func('; i=one(s,k)
open(W+'subcommands.go','w').write(s[:i]+'	{name: "compare-editor-code", writesLines: true, run: compareEditorCode},\n'+s[i:])
s=show('packages/envoy/cmd/dispatch/BUILD.bazel'); k='        "//packages/envoy/internal/dispatch/doctext",\n'; i=s.index(k)+len(k)
open(W+'cmd.BUILD','w').write(s[:i]+'        "//packages/envoy/internal/dispatch/doctext/compare",\n        "//packages/envoy/internal/dispatch/doctext/compare/stored",\n'+s[i:])
p='packages/envoy/internal/dispatch/pmdoc/BUILD.bazel'; s=show(p)
i=s.index('    name = "files_testdata_corpus_any_md"'); k='        "//packages/envoy/internal/dispatch/doctext:__pkg__",\n'; i=s.index(k,i)+len(k)
open(W+'pmdoc.BUILD','w').write(s[:i]+'        "//packages/envoy/internal/dispatch/doctext/compare:__pkg__",\n'+s[i:])
p='packages/proof-editor/BUILD.bazel'; s=show(p); k='''    name = "reads_doctexttest",
    srcs = [
'''; i=one(s,k)+len(k); k='        "scripts/edit-peer.ts",\n        "scripts/markdown-texts.ts",\n'; assert s[i:].startswith(k)
open(W+'editor.BUILD','w').write(s[:i]+'        "scripts/compared-texts.ts",\n        "scripts/edit-peer.ts",\n        "scripts/markdown-forms.ts",\n        "scripts/markdown-texts.ts",\n'+s[i+len(k):])
s=open(W+'cmd.BUILD').read(); k='# keep\ndispatch_build_test(\n    name = "dispatch_previous_publisher_recipients_off_test",\n'; i=one(s,k)
open(W+'cmd.BUILD','w').write(s[:i]+open(W+'editor-code-labels.txt').read()+s[i:])
