#!/usr/bin/env python3
"""usage: assemble.py <tip with wip> <served commit> <move.patch> <message file>

Writes a commit on <served commit>: the patch of the trial, the prepared files of stage/move-step,
and the rows of the moved cases. Prints the commit."""
import json, os, pathlib, subprocess, sys, tempfile
C='/legion/repos/github.com/cybermonklabs/legion'; T=pathlib.Path('/legion/scratch/tmp/doctree')
tip, served, patch, message = sys.argv[1:]
index=tempfile.mktemp(dir='/legion/scratch/tmp'); env=dict(os.environ, GIT_INDEX_FILE=index)
def git(*a, data=None):
    r=subprocess.run(['git','-C',C,*a],input=data,capture_output=True,env=env)
    if r.returncode: sys.exit(f"git {' '.join(a[:3])}: {r.stderr.decode()[:3000]}")
    return r.stdout
def put(path, body):
    sha=git('hash-object','-w','--stdin',data=body).decode().strip()
    git('update-index','--add','--cacheinfo',f'100644,{sha},{path}')
git('read-tree',served)
build='packages/envoy/internal/dispatch/pmdoc/BUILD.bazel'
put(build, git('show',f'{tip}:{build}'))
print(git('diff','--cached','--stat',served).decode())
git('apply','--cached','--whitespace=nowarn',patch)
S=T/'stage/move-step'
for f in sorted(p for p in S.rglob('*') if p.is_file()): put(str(f.relative_to(S)), f.read_bytes())
moved=set(json.load(open(T/'config.json'))['Tests'])
rows=git('show',f'{served}:bazel/test-case-exceptions.tsv').decode().split('\n')
mine=lambda l: l.startswith('//packages/envoy/internal/dispatch/pmdoc:pmdoc_test\t') and json.loads(l.split('\t')[2])[0] in moved
kept=[l for l in rows if not mine(l)]; print('rows dropped', len(rows)-len(kept))
put('bazel/test-case-exceptions.tsv','\n'.join(kept).encode())
tree=git('write-tree').decode().strip()
print(git('commit-tree',tree,'-p',served,'-F',message).decode().strip())
os.unlink(index)
