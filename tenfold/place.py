"""place.py <block_index_writers_test.go>: the helper that writes a new document gives its references the position of the document's event, as the server's own
write does (Server.QueueStampedEvent). Without it every link of a new document waits for the last batch of its index."""
import sys
f = sys.argv[1]; s = open(f).read()
i = s.index("func writeDocumentThroughTheRequestPathAs("); j = s.index("\n}\n", i)
body = s[i:j]
def one(a, b):
    global body
    assert body.count(a) == 1, (a, body.count(a)); body = body.replace(a, b)
one("	joined, ledger := service.Join(ctx, tx)\n", "	joined, ledger := service.Join(ctx, tx)\n	queued := write\n")
one("	if err := ledger.Commit(ctx); err != nil {\n", '''	if err := queued(joined, tx, func(b *store.WriteBatch) error {
		refs.QueueStamp(b, "artifact", artifactID)
		return nil
	}); err != nil {
		t.Fatalf("give the references of %s their position: %v", slug, err)
	}
	if err := ledger.Commit(ctx); err != nil {
''')
s = s[:i] + body + s[j:]
assert '"github.com/sjawhar/envoy/internal/dispatch/refs"' in s
open(f, "w").write(s)
