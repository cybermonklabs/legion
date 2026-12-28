import sys
import hashlib
import io
import json
import subprocess
import tarfile
from pathlib import Path

BASE = 'f752c1ed86948d1f1aa0edb3ac1d4fbfb4119456'
TREE = '9607164dfdacea6ece9d97e4d203b4dfd5d69420'
NEW = Path('.git/site-native-d57.tar.gz')
OLD = Path(sys.argv[1])
assert not NEW.exists()
patch = subprocess.check_output(['git', 'diff', '--binary', '--full-index', BASE, TREE])
assert patch
binding = json.dumps({'ref': {'base': BASE}, 'tree': {'combined': TREE}}).encode()
with tarfile.open(OLD, 'r:gz') as archive:
    probe = archive.extractfile('probe.py').read()
    common = archive.extractfile('common.py').read()
# Build the exact combined tree in a private index before creating a clean checkout.
old_line = b"print('PACK',git(src,'index-pack','--stdin',inp=(st/'inputs.pack').read_bytes()),flush=True)"
assert common.count(old_line) == 1
common = common.replace(old_line, b'''index = {'GIT_INDEX_FILE': str(tmp/'joint-index')}
git(src,'read-tree',refs['base'],env=index)
git(src,'apply','--cached','--check',str(st/'combined.patch'),env=index)
git(src,'apply','--cached',str(st/'combined.patch'),env=index)
assert git(src,'write-tree',env=index)==trees['combined']
ident = {'GIT_AUTHOR_NAME':'Verification', 'GIT_AUTHOR_EMAIL':'verification@example.invalid', 'GIT_COMMITTER_NAME':'Verification', 'GIT_COMMITTER_EMAIL':'verification@example.invalid'}
refs['combined'] = git(src,'commit-tree',trees['combined'],'-p',refs['base'],'-m','Verify the joint tool delivery tree',env=ident)
(A/'binding.json').write_text(json.dumps({'base':refs['base'],'tree':trees['combined'],'proof_commit':refs['combined']})+'\\n')''')
assert common.count(b'tempfile.mkdtemp()') == 1
common = common.replace(b'tempfile.mkdtemp()', b'tempfile.mkdtemp(dir="/work/tmp")')
restored = b" assert not git(w,'diff','--name-only','HEAD')"
assert probe.count(restored) == 1
probe = probe.replace(restored, restored + b'''
 run(w/pkg,'bun','run','check:go',tag='combined-check-go')
 run(w/pkg,'bun','run','typecheck',tag='combined-typecheck')
''')
probe = probe.replace(b"'--nobuild_event_json_file_path_conversion',target", b"'--nobuild_event_json_file_path_conversion','--test_output=errors',target")
with tarfile.open(NEW, 'w:gz') as archive:
    for name, blob in [('probe.py',probe),('common.py',common),('binding.json',binding),('combined.patch',patch)]:
        member = tarfile.TarInfo(name)
        member.size = len(blob)
        archive.addfile(member, io.BytesIO(blob))
print(NEW, hashlib.sha256(NEW.read_bytes()).hexdigest())
