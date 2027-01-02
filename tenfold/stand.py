"""stand.py <block_index_timed_test.go>: a document that a timed row writes gets the place of its version in the stored edits, as the server's own write of a
version gives it (queueVersionInsert: the head of the document's history). Without it the version cannot be read from the stored edits while somebody types,
and the index waits for the first pause."""
import sys
f = sys.argv[1]; s = open(f).read()
i = s.index("func (h *lockHolds) written("); j = s.index("\n}\n", i)
body = s[i:j]
a = "	settle(t, h.database, document)\n"
assert body.count(a) == 1, body
body = body.replace(a, a + '''	h.replica(t, `update artifact_versions set doc_update_version = (select max(version) from doc_updates where artifact_id = $1::uuid) where artifact_id = $1::uuid`, document)
	var place, head, first int64
	if err := h.database.Pool.QueryRow(context.Background(), `select v.doc_update_version, (select max(version) from doc_updates where artifact_id = $1::uuid), (select min(version) from doc_updates where artifact_id = $1::uuid)
		from artifact_versions v where v.artifact_id = $1::uuid`, document).Scan(&place, &head, &first); err != nil || place == 0 || place != head {
		t.Fatalf("version 1 of %s stands at %d of the stored edits %d to %d: %v", slug, place, first, head, err)
	}
	say("TICK version 1 of %s stands at stored edit %d", slug, place)
''')
open(f, "w").write(s[:i] + body + s[j:])
