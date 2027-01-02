#!/usr/bin/env python3
"""usage: build_files.py <commit holding both packages> <out root>: writes doctree/BUILD.bazel and pmdoc/BUILD.bazel"""
import pathlib, re, subprocess, sys
C='/legion/repos/github.com/cybermonklabs/legion'; commit, out = sys.argv[1], pathlib.Path(sys.argv[2])
D='packages/envoy/internal/dispatch/'
def git(*a): return subprocess.run(['git','-C',C,*a],capture_output=True,text=True,check=True).stdout
def go(pkg): return sorted(p.rsplit('/',1)[1] for p in git('ls-tree','--name-only',f'{commit}:{D}{pkg}').split('\n') and [f'x/{l}' for l in git('ls-tree','--name-only',f'{commit}:{D}{pkg}').split()] if p.endswith('.go'))
LABEL={'github.com/google/uuid':'@com_github_google_uuid//:uuid','golang.org/x/text/cases':'@org_golang_x_text//cases','golang.org/x/text/language':'@org_golang_x_text//language',
 'github.com/reearth/ygo/crdt':'@com_github_reearth_ygo//crdt','github.com/reearth/ygo/encoding':'@com_github_reearth_ygo//encoding','github.com/yuin/goldmark':'@com_github_yuin_goldmark//:goldmark'}
def label(i):
    if i in LABEL: return LABEL[i]
    if i.startswith('github.com/sjawhar/envoy/'): return '//packages/envoy/'+i.split('envoy/',1)[1]
    if i.startswith('github.com/yuin/goldmark/'): return '@com_github_yuin_goldmark//'+i.split('goldmark/',1)[1]
    if '.' in i.split('/')[0]: sys.exit('no label for '+i)
def deps(pkg, files):
    found=set()
    for f in files:
        s=git('show',f'{commit}:{D}{pkg}/{f}')
        for block in re.findall(r'^import \((.*?)^\)|^import (.*?)$',s,re.S|re.M):
            for i in re.findall(r'"([^"]+)"',block[0] or block[1]):
                l=label(i)
                if l and not l.endswith('/dispatch/'+pkg): found.add(l)
    return sorted(found,key=lambda l:(l.startswith('@'),l.replace(':','!')))
rows=lambda xs,n=8: ''.join(' '*n+f'"{x}",\n' for x in xs)
files=go('doctree'); lib=[f for f in files if not f.endswith('_test.go')]; tests=[f for f in files if f.endswith('_test.go')]
ldeps, tdeps = deps('doctree',lib), deps('doctree',tests)
data=[l for l in ['//packages/contracts:fixtures/minutes-attribute-values.json'] if any('minutes-attribute-values' in git('show',f'{commit}:{D}doctree/{t}') for t in tests)]
text=f'''load("//bazel/go:defs.bzl", "go_library", "go_test")

# gazelle:build_tags testhooks

go_library(
    name = "doctree",
    srcs = [
{rows(lib)}    ],
    importpath = "github.com/sjawhar/envoy/internal/dispatch/doctree",
    visibility = ["//packages/envoy:__subpackages__"],
    deps = [
{rows(ldeps)}    ],
)

go_test(
    name = "doctree_test",
    size = "small",
    timeout = "short",
    srcs = [
{rows(tests)}    ],
'''+(f'    data = [\n'+''.join(f'        "{d}",  # keep\n' for d in data)+'    ],\n' if data else '')+f'''    deadline = 60,  # keep
    embed = [":doctree"],
    shards = 1,  # keep
'''+(f'    deps = [\n{rows(tdeps)}    ],\n' if tdeps else '')+''')

# keep
filegroup(
    name = "reads_contracts",
    srcs = ["schema_generated.go"],
    visibility = ["//packages/contracts:__pkg__"],
)

# keep
filegroup(
    name = "reads_pi_legion",
    srcs = glob(
        ["**"],
        exclude = ["**/*_test.go"],
    ),
    visibility = ["//packages/pi-legion:__pkg__"],
)
'''
(out/D/'doctree').mkdir(parents=True,exist_ok=True); (out/D/'pmdoc').mkdir(parents=True,exist_ok=True)
(out/D/'doctree/BUILD.bazel').write_text(text)
b=git('show',f'{commit}:{D}pmdoc/BUILD.bazel')
files=go('pmdoc'); lib=[f for f in files if not f.endswith('_test.go')]; tests=[f for f in files if f.endswith('_test.go')]
def rule(b,head,srcs,dep):
    a=b.index(head); e=b.index('\n)\n',a); r=b[a:e]
    r=re.sub(r'(    srcs = \[\n).*?(    \],\n)',lambda m:m[1]+rows(srcs)+m[2],r,count=1,flags=re.S)
    r=re.sub(r'(    deps = \[\n).*?(    \],)',lambda m:m[1]+rows(dep)+m[2],r,count=1,flags=re.S)
    return b[:a]+r+b[e:]
b=rule(b,'go_library(\n    name = "pmdoc",',lib,deps('pmdoc',lib))
b=rule(b,'go_test(\n    name = "pmdoc_test",',tests,deps('pmdoc',tests))
i=b.index('name = "reads_contracts"'); j=b.index('"schema_generated.go",\n',i); b=b[:j].rstrip(' ')+b[j+len('"schema_generated.go",\n'):]
(out/D/'pmdoc/BUILD.bazel').write_text(b)
