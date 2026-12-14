package docs

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// VersionSourceInput is the prepared, owned capture of one version's producer input: the encoded
// source, the stored Markdown's SHA-256 and its ContentDigest, which is at FirstContentRevision. It
// is prepared before the write phase, since a WriteStep does no document work, and bound once, at
// queueVersionInsert's actual version number (bind). The zero value is no input, which
// queueVersionInsert refuses.
type VersionSourceInput struct {
	// markdown is the Markdown the input was prepared for, which the version it binds to must
	// store, and markdownSHA256 its SHA-256.
	markdown       string
	markdownSHA256 [32]byte
	source         []byte
	digest         [32]byte
	// prepareTook is how long preparing the input took, which the version write's capture line
	// reports beside the insert's own time (queueVersionInsert).
	prepareTook time.Duration
}

// errMissingVersionSource refuses a Markdown version whose writer holds no native input of that
// very Markdown: a version written so would have no source, and no later read of the room may
// stand in for the tree its writer held.
var errMissingVersionSource = errors.New("docs: a Markdown version has no captured source of its own")

// unstampedBuild is the recording build of a source written by a build no commit stamped
// (Deps.BuildCommit empty), since a source names the build that wrote it.
const unstampedBuild = "unstamped"

// prepareVersionSource captures tree, the tree a producer holds, as the source of a version that
// stores markdown, its rendering. The encoding is the source's own, so tree may change afterwards.
func prepareVersionSource(tree *pmdoc.Node, markdown string) (VersionSourceInput, error) {
	if tree == nil {
		return VersionSourceInput{}, fmt.Errorf("%w: its writer holds no tree", errMissingVersionSource)
	}
	started := time.Now()
	source, err := pmdoc.EncodeSource(tree)
	if err != nil {
		return VersionSourceInput{}, fmt.Errorf("encode the version's source: %w", err)
	}
	digest, err := pmdoc.ContentDigest(tree)
	if err != nil {
		return VersionSourceInput{}, fmt.Errorf("digest the version's content: %w", err)
	}
	return VersionSourceInput{
		markdown:       markdown,
		markdownSHA256: sha256.Sum256([]byte(markdown)),
		source:         source,
		digest:         digest,
		prepareTook:    time.Since(started),
	}, nil
}

// holds refuses in as the input of a version of artifactID storing markdown: no input at all, or
// one prepared for other Markdown.
func (in VersionSourceInput) holds(artifactID, markdown string) error {
	if in.source == nil {
		return fmt.Errorf("%w: a version of %s", errMissingVersionSource, artifactID)
	}
	if in.markdown != markdown {
		return fmt.Errorf("%w: the source a version of %s was given was captured for other Markdown", errMissingVersionSource, artifactID)
	}
	return nil
}

// bind is in as the written source of version number of artifactID, recorded by build.
func (in VersionSourceInput) bind(artifactID string, number int, build string) store.VersionSource {
	return store.VersionSource{
		ArtifactID:       artifactID,
		VersionNumber:    number,
		MarkdownSHA256:   in.markdownSHA256,
		CodecRevision:    pmdoc.SourceCodecRevision,
		SourceBytes:      in.source,
		ContentDigest:    in.digest,
		ContentRevisionP: pmdoc.FirstContentRevision.P,
		ContentRevisionS: pmdoc.FirstContentRevision.S,
		Basis:            store.SourceWritten,
		RecordingBuild:   build,
	}
}

// recordingBuild is the build a source this service writes names: its commit, or unstampedBuild.
func (s *Service) recordingBuild() string {
	if s.buildCommit == "" {
		return unstampedBuild
	}
	return s.buildCommit
}

// wroteVersionSource holds input as the source of the version this transaction next queues of
// artifactID (QueueVersion): the tree its whole-text write of the document selected (SeedText,
// ReplaceText).
func (l *Ledger) wroteVersionSource(artifactID string, input VersionSourceInput) {
	if l.versionSources == nil {
		l.versionSources = make(map[string]VersionSourceInput, 1)
	}
	l.versionSources[artifactID] = input
}

// dropVersionSource drops the input held for artifactID's next version, which a whole-text write
// does before it starts, so one that fails leaves none behind it.
func (l *Ledger) dropVersionSource(artifactID string) {
	delete(l.versionSources, artifactID)
}

// takeVersionSource takes the input held for artifactID's next version out of the ledger, so no
// later version of the transaction reuses it; the zero input where none is held.
func (l *Ledger) takeVersionSource(artifactID string) VersionSourceInput {
	input := l.versionSources[artifactID]
	delete(l.versionSources, artifactID)
	return input
}
