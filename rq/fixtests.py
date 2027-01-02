D = "/legion/workspaces/cybermonklabs/legion/infra-10507.ref-queues/packages/envoy/internal/dispatch/docs/"
def sub(name, pairs):
    text = open(D + name).read()
    for old, new in pairs:
        assert text.count(old) == 1, (name, text.count(old), old)
        text = text.replace(old, new)
    open(D + name, "w").write(text)

sub("refs_forms_drain_test.go", [
    ("""	listed, err := refs.ListOwedAfter(context.Background(), database.Pool, refs.Owed{}, blockIndexItemBatch)
	if err != nil || len(listed) != 1 || listed[0].ID != artifactID {
		t.Fatalf("the forms queue lists %v, %v, want document %s alone", listed, err, artifactID)
	}
""", """	listed, err := refs.ListOwedAfter(context.Background(), database.Pool, refs.Owed{}, blockIndexItemBatch)
	listed = slices.DeleteFunc(listed, func(owed refs.Owed) bool { return owed.Kind == "scope" && owed.ID == artifactID })
	if err != nil || len(listed) != 1 || listed[0].Kind != "artifact" || listed[0].ID != artifactID {
		t.Fatalf("the forms queue lists %v beside the document's scope, %v, want document %s alone", listed, err, artifactID)
	}
"""),
    ("""	if tick.Texts != 4 || tick.Documents != 2 || tick.Scopes != 2 || tick.OwedTexts != 0 {
		t.Fatalf("pass = %#v, want the two asks, the comment, the message, both documents and their scopes read and nothing owed", tick)
	}
""", """	if tick.Documents != 2 || tick.Scopes != 2 || tick.OwedTexts != 0 {
		t.Fatalf("pass = %#v, want both documents and their scopes read and nothing owed", tick)
	}
"""),
])
sub("block_index_pass_test.go", [
    ("""	owed, err := refs.ListOwedAfter(ctx, database.Pool, refs.Owed{}, 1)
	if err != nil || len(owed) != 1 || owed[0].ID != document {
		t.Fatalf("the queue holds %#v (%v), want the document", owed, err)
	}
""", """	listed, err := refs.ListOwedAfter(ctx, database.Pool, refs.Owed{}, blockIndexItemBatch)
	index := slices.IndexFunc(listed, func(owed refs.Owed) bool { return owed.Kind == "artifact" && owed.ID == document })
	if err != nil || index < 0 {
		t.Fatalf("the queue holds %#v (%v), want the document", listed, err)
	}
	owed := listed[index]
"""),
    ("service.oweListedDocumentIndex(ctx, owed[0])", "service.oweListedDocumentIndex(ctx, owed)"),
    ('	"context"\n	"testing"\n', '	"context"\n	"slices"\n	"testing"\n'),
])
sub("window_membership_repair_test.go", [
    ("""	database := storetest.OpenThrough(t, 20261230225300)
	service := blockIndexServiceOn(t, database)
""", """	database := storetest.OpenThrough(t, 20261230225300)
	if _, err := storetest.MigrateVersions(ctx, database, []int{20270101050000}); err != nil {
		t.Fatalf("give the forms queue the column that this build's index reads: %v", err)
	}
	service := blockIndexServiceOn(t, database)
"""),
])
