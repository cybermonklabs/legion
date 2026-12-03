package refs

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// IssueSeedReferences holds the pre-lock reads for the first indexing of a new issue's spec.
// Existing issue keys cannot be removed, and the primary spec cannot be removed or renamed.
// An absent key or primary spec in this project can appear while the create waits for its owner
// lock, including the issue and spec this create queues itself. Finish resolves those after
// the lock. Other projects' creates and edits to existing documents do not take this lock.
type IssueSeedReferences struct {
	tx                pgx.Tx
	reader            *Reader
	project           string
	mentions          text.PreparedMentions
	located           []text.Located
	refresh           bool
	issues, artifacts []string                  // Missing local targets to check under the lock.
	counted           map[Target]resolvedTarget // A zero target is a read that found no row.
}

// ReadIssueSeedReferences reads citation targets that do not need the new issue's key.
func ReadIssueSeedReferences(ctx context.Context, tx pgx.Tx, project string, actor model.Actor, mentions text.PreparedMentions, blocks *PreparedBlockIndex) (*IssueSeedReferences, error) {
	reader := NewReader(ctx, tx, actor, "artifact", "", text.Origins{})
	// The new document has no stored asks for Questions to resolve.
	reader.source.asked = true
	seed := &IssueSeedReferences{tx: tx, reader: reader, project: project, mentions: mentions}
	seed.located = seed.reader.ResolveMentions(mentions)
	var lookups map[string][]string
	var seen map[Target]struct{}
	add := func(target Target) {
		_, lookup := countedLookup(target)
		if lookup.Kind == "issue" {
			if _, known := seed.reader.source.issues[lookup.ID]; known {
				return
			}
		}
		if _, known := seen[lookup]; known {
			return
		}
		if seen == nil {
			seen = make(map[Target]struct{})
			lookups = make(map[string][]string)
		}
		seen[lookup] = struct{}{}
		lookups[lookup.Kind] = append(lookups[lookup.Kind], lookup.ID)
	}
	for _, mention := range seed.located {
		if target, ok := TargetOf(mention.Ref); ok {
			add(target)
		}
	}
	if blocks != nil {
		for _, pair := range blocks.pairs {
			add(pair.target)
		}
	}
	if len(lookups) != 0 {
		resolved, err := resolveCountedTargets(ctx, tx, lookups, nil)
		if err != nil {
			return nil, err
		}
		seed.counted = make(map[Target]resolvedTarget, len(seen))
		for lookup := range seen {
			entry := resolved[lookup.Kind][lookup.ID]
			if entry.reference != nil || entry.issue != "" || !seed.orderedByOwner(lookup) {
				seed.counted[lookup] = entry
			} else if lookup.Kind == "issue" {
				seed.issues = append(seed.issues, lookup.ID)
			} else {
				seed.artifacts = append(seed.artifacts, lookup.ID)
			}
		}
	}
	// A same-project issue or its primary spec may be created before this lock is granted.
	// Keep positive answers; other changes to items and blocks are not ordered by that lock.
	for key, exists := range seed.reader.source.issues {
		if !exists && seed.localIssue(key) {
			seed.issues = append(seed.issues, key)
			seed.refresh = true
		}
	}
	for key, whole := range seed.reader.items {
		if whole == "" && (seed.localIssue(key.scope.IssueKey) || seed.orderedByOwner(Target{Kind: "artifact", ID: key.scope.Document})) {
			delete(seed.reader.items, key)
			seed.refresh = true
		}
	}
	return seed, nil
}

func (s *IssueSeedReferences) localIssue(key string) bool {
	project, _, found := strings.Cut(key, "-")
	return found && project == s.project
}

func (s *IssueSeedReferences) orderedByOwner(target Target) bool {
	switch target.Kind {
	case "issue":
		return s.localIssue(target.ID)
	case "artifact":
		issue, slug, _ := strings.Cut(target.ID, "/")
		return slug == "spec" && s.localIssue(issue)
	}
	return false
}

// Finish reads local targets for a seed whose block index is deferred.
func (s *IssueSeedReferences) Finish(ctx context.Context) ([]text.Located, error) {
	var batch store.WriteBatch
	return s.finish(ctx, &batch)
}

// finish batches the remaining issue and artifact lookups with any pending block-parent read.
// Only the targets another create could have inserted in this project need to be checked again.
func (s *IssueSeedReferences) finish(ctx context.Context, batch *store.WriteBatch) ([]text.Located, error) {
	if len(s.issues) > 0 {
		batch.Queue("resolve changed issue references", issueTargetsStatement, s.issues).Query(func(rows pgx.Rows) error {
			found, err := scanIssueTargets(ctx, rows, s.issues)
			if err != nil {
				return err
			}
			if s.reader.source.issues == nil {
				s.reader.source.issues = make(map[string]bool, len(s.issues))
			}
			for _, key := range s.issues {
				_, s.reader.source.issues[key] = found[key]
			}
			return nil
		})
	}
	if len(s.artifacts) > 0 {
		batch.Queue("resolve changed artifact references", artifactTargetsStatement, s.artifacts).Query(func(rows pgx.Rows) error {
			found, err := scanArtifactTargets(ctx, rows, s.artifacts)
			if err != nil {
				return err
			}
			for _, key := range s.artifacts {
				s.counted[Target{Kind: "artifact", ID: key}] = found[key]
			}
			return nil
		})
	}
	if err := batch.Send(ctx, s.tx); err != nil {
		return nil, err
	}
	if s.refresh {
		s.reader.ctx = ctx
		s.located = s.reader.ResolveMentions(s.mentions)
	}
	return s.located, nil
}

// Located returns the resolved citations after PlanBlocks or Finish.
func (s *IssueSeedReferences) Located() []text.Located { return s.located }

func (s *IssueSeedReferences) CountedChanges(ctx context.Context, q Queryer, changed []Target) (model.ReferenceChanges, error) {
	return countedChanges(ctx, q, changed, s)
}

func (s *IssueSeedReferences) countedTargets(ctx context.Context, kind string, keys []string, read func([]string) (map[string]resolvedTarget, error)) (map[string]resolvedTarget, error) {
	resolved := make(map[string]resolvedTarget, len(keys))
	var missing []string
	pending := pendingOf(ctx)
	for _, id := range keys {
		if kind == "issue" {
			if exists, seen := s.reader.source.issues[id]; seen {
				if exists {
					resolved[id] = changedIssue(id)
				}
				continue
			}
			if pending != nil && pending.PendingIssue(id) {
				resolved[id] = changedIssue(id)
				continue
			}
		}
		if entry, seen := s.counted[Target{Kind: kind, ID: id}]; seen {
			if entry.reference != nil || entry.issue != "" {
				resolved[id] = entry
			}
			continue
		}
		if kind == "artifact" && pending != nil {
			if uuid, ref, queued := pending.PendingArtifact(id); queued {
				resolved[id] = resolvedTarget{reference: &model.ChangedReference{Kind: "artifact", ID: uuid, Ref: ref}}
				continue
			}
		}
		missing = append(missing, id)
	}
	if len(missing) != 0 {
		found, err := read(missing)
		if err != nil {
			return nil, err
		}
		for id, entry := range found {
			resolved[id] = entry
		}
	}
	return resolved, nil
}
