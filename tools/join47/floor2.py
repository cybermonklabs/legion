"""floor2.py <tree> <release tag> <merge commit of #17019> <source dir>: the rollback floor of the second part, from legion-envoy-v102.0.0; reads the files from <source dir>, writes them to <tree>."""
import sys,re,pathlib
tree,tag,commit,src=pathlib.Path(sys.argv[1]),sys.argv[2],sys.argv[3],pathlib.Path(sys.argv[4])
m=re.fullmatch(r'legion-envoy-v(\d+)\.\d+\.\d+',tag); assert m and re.fullmatch('[0-9a-f]{40}',commit)
OLD,OC='legion-envoy-v102.0.0','328134a6d8647e883f0ed6560cbe0c73fed35528'; shift=int(m[1])-102; short=commit[:12]
E='packages/envoy/'; X='docs/site/src/content/docs/dispatch/'
def edit(f,*pairs):
    t=(src/f).read_text()
    for a,b in pairs:
        assert t.count(a)==1,(f,t.count(a),a[:80]); t=t.replace(a,b)
    out(f,t)
def out(f,t): (tree/f).parent.mkdir(parents=True,exist_ok=True); (tree/f).write_text(t); print(f)
edit(E+'scripts/dispatch-build-pins.txt',('ROLLBACK_FLOOR_COMMIT='+OC,'ROLLBACK_FLOOR_COMMIT='+commit))
edit(E+'cmd/dispatch/twobuild_step_test.go',('const rollbackFloorRelease = "'+OC+'"','const rollbackFloorRelease = "'+commit+'"'))
edit(E+'scripts/build-dispatch-build.sh',('readonly release_floor='+OLD,'readonly release_floor='+tag))
f=E+'scripts/newest-public-release.test.sh'; t=(src/f).read_text()
out(f,re.sub(r'legion-envoy-v(10[2-9]|11\d)\.(?:0\.0(?![0-9]))?',lambda q: tag if q[0]==OLD else 'legion-envoy-v%d.%s'%(int(q[1])+shift,q[0].split('.',1)[1]),t))
edit(X+'server/processes.md',
 ('Before deploying this version, deploy `'+OLD+'` or a later release to every serving Dispatch process, and check each process\'s commit through `/healthz`.\n',
  'Before deploying this version, deploy `'+tag+'` or a later release to every serving Dispatch process, and check each process\'s commit through `/healthz`.\nAn earlier release drops the sizes of a waiting edit, which this version records (Stored documents: the sizes of a waiting edit, under [Two builds at once](#two-builds-at-once)).\n'),
 ('Do not roll Dispatch back past `'+OLD+'` (`328134a6d864`), the deployment\'s rollback floor; fix forward instead.\n',
  'Do not roll Dispatch back past `'+tag+'` (`'+short+'`), the deployment\'s rollback floor; fix forward instead.\nA build without cybermonklabs/legion#17019 drops the sizes of a waiting edit, and the document can then fail to load.\n'),
 ('An older build reads or writes columns of `events` that this version has removed (','A build before `'+OLD+'` reads or writes columns of `events` that this version has removed ('),
 *([('Once a build that records the sizes of waiting edits has served, do not roll back past the first build that reads them (Stored documents: the sizes of a waiting edit, under [Two builds at once](#two-builds-at-once)).\n','')] if 'Once a build that records the sizes of waiting edits has served' in (src/(X+'server/processes.md')).read_text() else []))
edit(X+'running-dispatch.md',
 ('\n7. Upgrade to this version, or start the auto-deployer\'s service again, which does it for you.\n','\n7. Run `'+tag+'` or a later release on every server, since no server of an earlier release may run beside this version.\n   Then upgrade to this version, or start the auto-deployer\'s service again, which does it for you.\n'),
 ('Do not roll Dispatch back past `'+OLD+'` (`328134a6d864`), the rollback floor: an older build reads or writes columns of `events` that this version has removed.\n',
  'Do not roll Dispatch back past `'+tag+'` (`'+short+'`), the rollback floor.\nA build without cybermonklabs/legion#17019 drops the sizes of a waiting edit, which this version records, and the document can then fail to load.\nA build before `'+OLD+'` reads or writes columns of `events` that this version has removed.\n'),
 ('This version goes back to `'+OLD+'` with no step, and to nothing older:','This version goes back to `'+tag+'` with no step, and to nothing older:'))
edit('packages/dispatch/e2e/README.md',('The previous-release floor is `'+OLD+'`.','The previous-release floor is `'+tag+'`.'))
