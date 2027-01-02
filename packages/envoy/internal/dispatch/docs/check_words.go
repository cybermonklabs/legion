package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type checkWordsKey struct {
	artifact, block string
	version         int
}

type checkWordStamp struct {
	version int
	digest  string
}

type checkWordsHistory struct {
	current []string
	stored  bool
	moved   map[checkWordStamp]bool
}

type checkWordsSnapshot struct {
	artifact string
	version  int
}

// CheckWordsMemo answers whether the words a result was recorded against moved from a check's
// words, the one test of "the same words" that every read and write of a check's results takes:
// they did not move where the result names the check's version or text sum, or where the text it
// was recorded against differs from the check's text in branches alone (EqualCheckWords). It
// reads each text once.
type CheckWordsMemo struct {
	checks    map[checkWordsKey]checkWordsHistory
	snapshots map[checkWordsSnapshot]map[string]string
}

// Annotate sets check_words_moved on each result of check that holds none.
func (m *CheckWordsMemo) Annotate(ctx context.Context, q store.Queryer, check *displaymodel.CheckBlock) error {
	for index := range check.Results {
		result := &check.Results[index]
		if result.CheckWordsMoved != nil {
			continue
		}
		moved, err := m.Moved(ctx, q, check, result)
		if err != nil {
			return err
		}
		result.CheckWordsMoved = &moved
	}
	return nil
}

// Moved reports whether the words result was recorded against moved from the words of check,
// whose Version and SHA256 name the block index's changed version and text sum of its words.
func (m *CheckWordsMemo) Moved(ctx context.Context, q store.Queryer, check *displaymodel.CheckBlock, result *displaymodel.CheckResult) (bool, error) {
	if check.SHA256 == result.CheckSHA256 || check.Version == result.CheckVersion {
		return false, nil
	}
	key := checkWordsKey{check.ArtifactID, check.BlockID, check.Version}
	history := m.checks[key]
	if !history.stored {
		stored, err := m.RecordedCheckText(ctx, q, key.artifact, key.block, key.version, check.SHA256)
		if err != nil {
			return false, err
		}
		if stored != "" {
			history.current = append(history.current, stored)
		}
		history.stored, history.moved = true, make(map[checkWordStamp]bool)
		if m.checks == nil {
			m.checks = make(map[checkWordsKey]checkWordsHistory)
		}
		m.checks[key] = history
	}
	if len(history.current) == 0 {
		return true, nil
	}
	stamp := checkWordStamp{result.CheckVersion, result.CheckSHA256}
	moved, held := history.moved[stamp]
	if !held {
		previous, err := m.RecordedCheckText(ctx, q, key.artifact, key.block, stamp.version, stamp.digest)
		if err != nil {
			return false, err
		}
		moved = !slices.ContainsFunc(history.current, func(current string) bool { return EqualCheckWords(previous, current) })
		history.moved[stamp] = moved
	}
	return moved, nil
}

// HoldWords makes text the words of block at version for the memo's later answers. With alone,
// they are its only words there; otherwise the memo also reads the block index's text of that
// version.
func (m *CheckWordsMemo) HoldWords(artifact, block string, version int, text string, alone bool) {
	if m.checks == nil {
		m.checks = make(map[checkWordsKey]checkWordsHistory)
	}
	history := checkWordsHistory{current: []string{text}}
	if alone {
		history.stored, history.moved = true, make(map[checkWordStamp]bool)
	}
	m.checks[checkWordsKey{artifact, block, version}] = history
}

// RecordedCheckText is the text of block at version: the block index's text of that version, or
// else the block's text in the stored Markdown of that version. Recovered Markdown is evidence
// only if it matches the digest recorded with the result, so it answers "" otherwise.
func (m *CheckWordsMemo) RecordedCheckText(ctx context.Context, q store.Queryer, artifact, block string, version int, digest string) (string, error) {
	text, err := refs.RecordedBlockTextAt(ctx, q, artifact, block, version)
	if err != nil || text != "" || version <= 0 {
		return text, err
	}
	key := checkWordsSnapshot{artifact, version}
	texts, held := m.snapshots[key]
	if !held {
		tree, _, err := StoredCheckVersionTree(ctx, q, artifact, version, true)
		var unreadable *refs.UnreadableVersionError
		if err != nil && !errors.As(err, &unreadable) {
			return "", err
		}
		texts = CheckTextsOfTree(tree)
		if m.snapshots == nil {
			m.snapshots = make(map[checkWordsSnapshot]map[string]string)
		}
		m.snapshots[key] = texts
	}
	if text := texts[block]; text != "" && refs.BlockTextSum(text) == digest {
		return text, nil
	}
	return "", nil
}

// StoredCheckVersionTree reads the stored Markdown of version of a Verification document back
// into a tree. With onlyUnindexed, a version the block index holds reads as no tree. It answers
// whether the block index holds the version.
func StoredCheckVersionTree(ctx context.Context, q versions.Querier, artifactID string, version int, onlyUnindexed bool) (*pmdoc.Node, bool, error) {
	var markdown *string
	stored := versions.Stored{Number: version}
	unreadable := func(cause error) error {
		return &refs.UnreadableVersionError{ArtifactID: artifactID, Version: version, Cause: cause}
	}
	var indexed bool
	err := q.QueryRow(ctx, `
		select case when not $3 or not i.indexed then `+versions.TextOf("v")+` end,
		       coalesce(`+versions.SchemaVersionOf("v")+`, 0), i.indexed
		from artifact_versions v cross join lateral (select exists (
			select 1 from document_indexed_versions i where i.artifact_id = v.artifact_id and i.version = v.number
		) as indexed) i
		where v.artifact_id = $1 and v.number = $2
	`, artifactID, version, onlyUnindexed).Scan(&markdown, &stored.SchemaVersion, &indexed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, unreadable(errors.New("Dispatch stores no such version"))
	}
	if err != nil {
		return nil, false, fmt.Errorf("read Verification %s version %d: %w", artifactID, version, err)
	}
	if onlyUnindexed && indexed {
		return nil, true, nil
	}
	if markdown == nil {
		return nil, indexed, unreadable(errors.New("it has no stored Markdown"))
	}
	stored.Text = *markdown
	if !indexed {
		stored.Text = lineending.ToLF(stored.Text)
	}
	tree, err := ReadStoredVersion(stored)
	if err != nil {
		return nil, indexed, unreadable(err)
	}
	return tree, indexed, nil
}

// CheckTextsOfTree is the text of each check block of tree, by block id, as tree renders.
func CheckTextsOfTree(tree *pmdoc.Node) map[string]string {
	if tree == nil {
		return nil
	}
	markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return nil
	}
	return CheckTexts(markdown, offsets)
}

// CheckTexts is the text of each check block of markdown, by block id.
func CheckTexts(markdown string, offsets []pmdoc.BlockOffset) map[string]string {
	texts := make(map[string]string)
	for _, offset := range offsets {
		if offset.Type == "check" {
			texts[offset.ID] = markdown[offset.From:offset.To]
		}
	}
	return texts
}

// EqualCheckWords reports whether two texts of a check block hold the same words: the same body,
// however Markdown spells it where neither body holds a bracket that could open a reference to
// another part of its document, and the same attributes, branches aside.
func EqualCheckWords(before, after string) bool {
	beforeOpen, beforeBody, beforeLine := strings.Cut(before, "\n")
	afterOpen, afterBody, afterLine := strings.Cut(after, "\n")
	if !beforeLine || !afterLine {
		return false
	}
	beforeKind, beforeAttrs, beforeOK := pmdoc.ParseTypedDirectiveOpen(strings.TrimSuffix(beforeOpen, "\r"))
	afterKind, afterAttrs, afterOK := pmdoc.ParseTypedDirectiveOpen(strings.TrimSuffix(afterOpen, "\r"))
	if !beforeOK || !afterOK || beforeKind != "check" || afterKind != "check" {
		return false
	}
	delete(beforeAttrs, "branches")
	delete(afterAttrs, "branches")
	if !maps.Equal(beforeAttrs, afterAttrs) {
		return false
	}
	return beforeBody == afterBody || !strings.ContainsRune(beforeBody+afterBody, '[') && equalCheckBodies(before, after)
}

func equalCheckBodies(before, after string) bool {
	beforeCheck, afterCheck := parsedCheck(before), parsedCheck(after)
	return beforeCheck != nil && afterCheck != nil && equalChildren(beforeCheck, afterCheck)
}

func equalChildren(before, after *pmdoc.Node) bool {
	if len(before.Children) != len(after.Children) {
		return false
	}
	for index, child := range before.Children {
		if !child.Equal(after.Children[index]) {
			return false
		}
	}
	return true
}

func parsedCheck(text string) *pmdoc.Node {
	tree, err := pmdoc.Parse(unnestedCheckText(text))
	if err != nil {
		return nil
	}
	checks := checkBlockNodes(tree)
	if len(checks) != 1 {
		return nil
	}
	return checks[0]
}

func unnestedCheckText(text string) string {
	lines := strings.Split(text, "\n")
	closing := lines[len(lines)-1]
	prefix := strings.TrimRight(closing, ":")
	if prefix == "" || prefix == closing || strings.Trim(prefix, "> ") != "" {
		return text
	}
	bare := strings.TrimRight(prefix, " ")
	for index := 1; index < len(lines); index++ {
		if line, nested := strings.CutPrefix(lines[index], prefix); nested {
			lines[index] = line
		} else if strings.TrimRight(lines[index], " ") == bare {
			lines[index] = ""
		}
	}
	return strings.Join(lines, "\n")
}
