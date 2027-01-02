"""floor3.py <commit to edit> <release tag> <merge commit of #17019> <out dir>: the rollback floor of the second part, from legion-envoy-v102.3.0; writes the changed files to <out dir> and their paths to <out dir>/paths."""
import sys,re,pathlib,subprocess
base,tag,commit,tree=sys.argv[1],sys.argv[2],sys.argv[3],pathlib.Path(sys.argv[4])
assert re.fullmatch(r'legion-envoy-v\d+\.\d+\.\d+',tag) and re.fullmatch('[0-9a-f]{40}',commit)
OLD,OC='legion-envoy-v102.3.0','42f3fd732fbc027913c1fac3ba204dd153ce5044'; short=commit[:12]; num=tag.split('-v')[1]
E='packages/envoy/'; X='docs/site/src/content/docs/dispatch/'; paths=[]
def edit(f,*pairs):
    t=subprocess.run(['git','-C','push-clone.git','show',f'{base}:{f}'],check=True,capture_output=True,text=True).stdout
    for a,b in pairs:
        assert t.count(a)==1,(f,t.count(a),a[:90]); t=t.replace(a,b)
    (tree/f).parent.mkdir(parents=True,exist_ok=True); (tree/f).write_text(t); paths.append(f)
LOST='A build without cybermonklabs/legion#17019 drops the sizes of a waiting edit, which this version records, and the document can then fail to load'
edit(E+'scripts/dispatch-build-pins.txt',('PREVIOUS_RELEASE_COMMIT='+OC,'PREVIOUS_RELEASE_COMMIT='+commit),('ROLLBACK_FLOOR_COMMIT='+OC,'ROLLBACK_FLOOR_COMMIT='+commit))
edit(E+'cmd/dispatch/twobuild_step_test.go',('const rollbackFloorRelease = "'+OC+'"','const rollbackFloorRelease = "'+commit+'"'))
edit(E+'scripts/build-dispatch-build.sh',('readonly release_floor='+OLD,'readonly release_floor='+tag))
edit('packages/dispatch/e2e/tools/retention-pair.ts',('const floorTag = "'+OLD+'"','const floorTag = "'+tag+'"'))
edit('packages/dispatch/e2e/README.md',('The previous-release floor is `'+OLD+'`.','The previous-release floor is `'+tag+'`.'))
edit(E+'internal/dispatch/store/store.go',('then '+OLD+' on every server','then '+tag+' on every server'))
edit(E+'loadtest/README.md',('then `'+OLD+'`, and then a current build','then `'+tag+'`, and then a current build'))
edit(E+'deploy/README.md',('`legion-envoy-v91.0.0` or `'+OLD+'`','`legion-envoy-v91.0.0` or `'+tag+'`'),('`91.0.0` or `102.3.0`','`91.0.0` or `'+num+'`'),('`ENVOY_IMAGE_TAG=102.3.0`','`ENVOY_IMAGE_TAG='+num+'`'))
edit(X+'server/processes.md',
 ('Before deploying this version, deploy `'+OLD+'` or a later release','Before deploying this version, deploy `'+tag+'` or a later release'),
 ('so that process misses each follow and leave that this version takes.\n','so that process misses each follow and leave that this version takes.\nA process of a release before `'+tag+'` drops the sizes of a waiting edit, which this version records (Stored documents: the sizes of a waiting edit, under [Two builds at once](#two-builds-at-once)).\n'),
 ('Do not roll Dispatch back past `'+OLD+'` (`42f3fd732fbc`), the deployment\'s rollback floor; fix forward instead.\n','Do not roll Dispatch back past `'+tag+'` (`'+short+'`), the deployment\'s rollback floor; fix forward instead.\n'+LOST+'.\n'),
 ('A build without cybermonklabs/legion#20182 reads','A build without cybermonklabs/legion#20182 also reads'),
 ('Once a build that records the sizes of waiting edits has served, do not roll back past the first build that reads them (Stored documents: the sizes of a waiting edit, under [Two builds at once](#two-builds-at-once)).\n',''))
edit(X+'running-dispatch.md',
 ('and step 6 runs `'+OLD+'`.','and step 6 runs `'+tag+'`.'),
 ('A database that a release from `legion-envoy-v102.0.0` to `legion-envoy-v102.2.0` serves, and that has no such work, starts at step 6.','A database that `legion-envoy-v102.0.0` or a later release before `'+tag+'` serves, and that has no such work, starts at step 6.'),
 ('6. Upgrade every Dispatch process to `'+OLD+'`.','6. Upgrade every Dispatch process to `'+tag+'`.'),
 ('misses each follow and leave of a comment\'s thread that this version takes.\n','misses each follow and leave of a comment\'s thread that this version takes.\n   One before `'+tag+'` drops the sizes of a waiting edit, which this version records.\n'),
 ('This version goes back to `'+OLD+'` with no step','This version goes back to `'+tag+'` with no step'),
 ('Do not roll Dispatch back past `'+OLD+'` (`42f3fd732fbc`), the rollback floor, for two reasons ([Two builds at once](/legion/dispatch/server/processes/#two-builds-at-once)):\n\n','Do not roll Dispatch back past `'+tag+'` (`'+short+'`), the rollback floor, for three reasons ([Two builds at once](/legion/dispatch/server/processes/#two-builds-at-once)):\n\n- '+LOST+'.\n\n'))
edit(E+'.changes/unreleased/waiting-edit-size-Changed-20261231-120000.yaml',
 ('''connects again later, and keeps the edit in the browser. Deploy this build only when no server of a
  build older than the previous one is left, and roll back to the previous build at most.
''','''connects again later, and keeps the edit in the browser. Run `'''+tag+'''` on every
  server first, and do not go back to an older release: it drops the sizes of a waiting edit.
'''))
(tree/'paths').write_text('\n'.join(paths)+'\n'); print(len(paths),'files')
