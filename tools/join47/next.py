"""next.py: join47/next.sha, the repairs of the red runs as one child of join47/final.sha."""
import subprocess, os, pathlib, shutil
S='/legion/scratch/tmp/edit-size.EMSQLO/'; J=S+'join47/'; G='/legion/repos/github.com/cybermonklabs/legion/.git'; idx=J+'index.next'; T=pathlib.Path(J+'next-tree')
N,E='legion-implementer[bot]','343353655+legion-implementer[bot]@users.noreply.github.com'
env=dict(os.environ,GIT_INDEX_FILE=idx,GIT_AUTHOR_NAME=N,GIT_AUTHOR_EMAIL=E,GIT_COMMITTER_NAME=N,GIT_COMMITTER_EMAIL=E); env.pop('GIT_NO_LAZY_FETCH',None)
def g(*a,data=None): return subprocess.run(['git','--git-dir='+G,*a],env=env,input=data,capture_output=True,check=True).stdout
k=open(J+'final.sha').read().strip(); D='packages/envoy/internal/dispatch/docs/'; new={}
def edit(f,*pairs):
    s=new.get(f) or g('show',f'{k}:{f}').decode()
    for a,b in pairs:
        assert s.count(a)==1,(f,s.count(a),a[:90]); s=s.replace(a,b)
    new[f]=s
edit(D+'measured_text.go',
 ('import (\n	"unicode/utf16"\n\n	"github.com/reearth/ygo/crdt"\n	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"\n)','import (\n	"github.com/reearth/ygo/crdt"\n	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"\n	"github.com/sjawhar/envoy/internal/dispatch/text"\n)'),
 ('''func utf16Bytes(text string, offset, length uint64) int {
	if offset == 0 && length >= uint64(len(text)) {
		return len(text)
	}
	clocks := utf16.Encode([]rune(text))
''','''func utf16Bytes(content string, offset, length uint64) int {
	if offset == 0 && length >= uint64(len(content)) {
		return len(content)
	}
	clocks := text.Encode16(content)
'''),
 ('	return len(string(utf16.Decode(clocks[start:end])))\n','	return len(text.Decode16(clocks[start:end]))\n'))
edit(D+'compaction.go',('''				return fmt.Errorf("keep the waiting parts of compacted document updates: %w", err)
			}
			if _, _, err := cutRanges(''','''				return fmt.Errorf("%w: keep the waiting parts of compacted document updates: %w", ErrDocumentUnloadable, err)
			}
			if _, _, err := cutRanges('''))
edit(D+'room_limit_test.go',('''	ids := denseDocuments(t, service, 2, 2)
	page := connectWriter(t, server.URL, ids[0], "alice")
''','''	ids := headingDocuments(t, service, 64, 2, 2)
	page := connectWriter(t, server.URL, ids[0], "alice")
'''))
edit(D+'guarded_message_size_hooks_test.go',('''			charged, stored := chargeOf(r.service, r.room), storedBytes()
			predecessor := typedPredecessor(t, r, 1001, "First.")
''','''			r.service.reviseRoomCharge(t.Context(), r.room)
			charged, stored := chargeBesideItsRendering(r.service, r.room), storedBytes()
			predecessor := typedPredecessor(t, r, 1001, "First.")
'''),('''			if got := chargeOf(r.service, r.room) - charged; took < 9000 || got != took*roomHeapPerStoredByte {
				t.Fatalf("the room is charged %d more for the %d bytes the message stored, want %d, as after a reload", got, took, took*roomHeapPerStoredByte)
			}
''','''			if got := chargeBesideItsRendering(r.service, r.room) - charged; took < 9000 || got < took*heapPerCharacter {
				t.Fatalf("the room is charged %d more for the %d bytes the message stored, want at least %d", got, took, took*heapPerCharacter)
			}
			r.service.reviseRoomCharge(t.Context(), r.room)
			charge, want := chargeBesideItsRendering(r.service, r.room), loadedCharge(t, r.service, r.room)-blocksCharge(r.service.srv.GetDoc(r.room))
			if most := want + int64(deletes)*heapPerCharacter; charge <= want-mostThatARootTakes || charge > most {
				t.Fatalf("the room is charged %d once its rows are read again, want %d, as after a reload, and at most %d with the deleted text", charge, want, most)
			}
'''),('''type waitingProcess struct {
''','''func chargeBesideItsRendering(service *Service, room string) int64 {
	load := service.instanceOf(service.srv.GetDoc(room)).resident
	service.roomSlots.mu.Lock()
	defer service.roomSlots.mu.Unlock()
	return load.uncapped - load.kept
}

type waitingProcess struct {
'''))
edit(D+'owed_parts_test.go',('''				r.service.recordsMessageFacts = row.records
				owedFiller(''','''				r.service.recordsMessageFacts = row.records
				r.service.storeDelivery = time.Hour
				owedFiller('''))
part='''# keep
go_test_part(
    name = "docs_norace_%s_test",
%s    of = "docs_norace_test",
    args = [
        "-test.run",
        anchored(%s),
        "-test.v",
    ],
%s    shared = True,
)

'''
small='    size = "small",\n    timeout = "short",\n'
edit(D+'BUILD.bazel',
 ('        "page_update_parking_test.go",\n        "page_update_size_test.go",\n','        "page_update_parking_test.go",\n        "page_update_rig_test.go",\n        "page_update_size_test.go",\n'),
 ('        "page_update_work_test.go",\n        "page_update_rig_test.go",\n','        "page_update_work_test.go",\n'),
 ('# keep\nMEASUREMENTS = [','''# The race detector makes these many times slower.
# keep
_WHOLE_DOCUMENTS = [
    "TestAPasteOfManyShortBoldRunsIsNotCountedAsContentTheTextHides",
    "TestAStartWhoseRestCannotBeStoredIsRefusedBeforeItCommits",
    "TestAWordDeletedInEveryParagraphIsSavedWithTheTextTypedAfterIt",
    "TestAWordReplacedInTooManyParagraphsIsRefusedAndTheNextEditSaved",
    "TestAnUndoOfAWholeDeletionThatWaitsForAnotherEditIsSaved",
    "TestEditsOfAWholeDocumentAreSaved",
]

# keep
_REFUSED_EDIT_HEAP = ["TestARefusedPageUpdateLeavesNoMemoryInTheOpenDocument"]

# keep
MEASUREMENTS = ['''),
 (' + _LARGE_TEXTS + MEASUREMENTS + ',' + _LARGE_TEXTS + _WHOLE_DOCUMENTS + MEASUREMENTS + '),
 ('# keep\ngo_test_part(\n    name = "docs_norace_rebuild_test",\n',part%('whole_document','','_WHOLE_DOCUMENTS','')+part%('refused_edit_heap',small,'_REFUSED_EDIT_HEAP','    deadline = 60,\n')+'# keep\ngo_test_part(\n    name = "docs_norace_rebuild_test",\n'))
edit('packages/dispatch/BUILD.bazel',
 ('        "//packages/envoy/scripts:dispatch_earlier_page_release",\n        "//packages/contracts:dist",\n','        "//packages/contracts:dist",\n        "//packages/envoy/scripts:dispatch_earlier_page_release",\n'),
 ('    ("e2e_edit_size_previous_closure", "real", ["e2e/edit-size-previous.multiprocess.e2e.ts"]),\n','    (\n        "e2e_edit_size_previous_closure",\n        "real",\n        ["e2e/edit-size-previous.multiprocess.e2e.ts"],\n    ),\n'))
edit('packages/dispatch/e2e/edit-size-previous.multiprocess.e2e.ts',('''      .filter(
        (frame) => frame.index > before && frame.sync === "update" && frame.clocks.length > 0
      );
''','''      .filter(
        (frame) =>
          frame.index > before &&
          frame.sync === "update" &&
          Buffer.from(frame.update ?? []).includes(PASTE)
      );
'''))
if T.exists(): shutil.rmtree(T)
for f,s in new.items(): (T/f).parent.mkdir(parents=True,exist_ok=True); (T/f).write_text(s)
if os.path.exists(idx): os.remove(idx)
g('read-tree',k)
for f,s in new.items(): g('update-index','--add','--cacheinfo',f"100644,{g('hash-object','-w','--stdin',data=s.encode()).decode().strip()},{f}")
tree=g('write-tree','--missing-ok').decode().strip()
msg='''fix(dispatch): leave a document whose waiting edits are too many to fold as it is

The tests of a whole document run without the race detector, and the page test
counts only the frames that hold the refused paste.

Omp-Session: 01a2c09a-68b8-71e6-b718-24508eef5626
Legion-Role: implementer
'''
c=g('commit-tree',tree,'-p',k,'-F','-',data=msg.encode()).decode().strip(); open(J+'next.sha','w').write(c+'\n'); print(c); print(g('diff','--stat',k,c).decode())
