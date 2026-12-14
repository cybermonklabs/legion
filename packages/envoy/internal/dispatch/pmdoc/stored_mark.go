package pmdoc

// EntryMode is how the Markdown of a stored version entered the store: as the writer's own
// rendering of a tree it held (EntryNative), or as a person's whole text (EntryUpload), whose
// leading U+FEFF is a byte order mark the upload's parse dropped. Its zero value is the upload, so
// a stamp that names no entry never keeps a mark.
type EntryMode int

const (
	EntryUpload EntryMode = iota
	EntryNative
)

// ProducerStamp is what a version's producer row says of the version: the renderer revision that
// produced its Markdown, how that Markdown entered the store, and whether the row's digest is the
// SHA-256 of the bytes the version stores now. A row whose digest is not is no producer of these
// bytes.
type ProducerStamp struct {
	Renderer      int
	Entry         EntryMode
	DigestMatches bool
}

// StoredStamp is what a reader of one stored version weighs to read its leading U+FEFF: whether
// the version is Markdown (its markdown column is not null, the empty string included; a file
// version or a typeless row is not), the renderer_version its writer stamped (nil for none), and
// its producer row (nil for none). It is read from the version's own columns, never from what its
// artifact is now: a file version stays one after its artifact becomes a document.
type StoredStamp struct {
	IsMarkdown bool
	Renderer   *int
	Producer   *ProducerStamp
}

// IsLiteralWriter reports whether renderer is a revision that writes a leading U+FEFF of a tree as
// the character itself, so that a version it rendered starts with a literal mark that is content.
// Renderer 9 is the writer of the release this one rolls back to, and a literal output profile
// writes renderer 9's bytes and stamps 9. Renderer 10 writes the mark as a character reference,
// and an earlier revision qualifies only once its writer's behaviour is established.
func IsLiteralWriter(renderer int) bool {
	return renderer == 9
}

// StoredMarkMode is how a reader of the stored version s describes reads its leading U+FEFF. A
// literal writer's rendering of a tree that starts with U+FEFF stores the character, so the
// version keeps it (KeepLeadingMark) where its producer is proven to be such a writer rendering a
// tree of its own: a valid producer row naming a literal writer with native entry, or, where no
// valid producer row stands, a renderer_version of a literal writer, which is how a release that
// writes no producer row leaves its versions. Everything else drops it as a byte order mark
// (DropLeadingMark), as a whole text is read: a file or typeless row, an upload, a writer of
// another revision, an unstamped version, and a producer row whose digest is not the stored
// bytes', which falls back to the stamp.
func StoredMarkMode(s StoredStamp) LeadingMarkMode {
	if !s.IsMarkdown {
		return DropLeadingMark
	}
	if p := s.Producer; p != nil && p.DigestMatches {
		if p.Entry == EntryNative && IsLiteralWriter(p.Renderer) {
			return KeepLeadingMark
		}
		return DropLeadingMark
	}
	if s.Renderer != nil && IsLiteralWriter(*s.Renderer) {
		return KeepLeadingMark
	}
	return DropLeadingMark
}
