package cireconcile

import (
	"context"
	"strconv"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// readStart is this process's start read: at its first pass that read the heads it takes up
// (headsToTakeUp), before it takes up any of them, it reads the record of each of those heads, at
// most UnreadPerPass, from the CI bucket alone (cistore's ReadHead), within the pass's bound, and
// logs at INFO what the bucket holds of them, so the log shows what a new process starts with
// before any read of GitHub changes it. It sends GitHub nothing, and it runs once, whatever it
// found; the pass then takes the heads up as every pass does.
//
// Each head the bucket holds no record of is named on a line of its own, `ci reconcile start: no
// record for head`, with repository, pr and sha, the head as its row names it, as the repair line
// names it (noteRepair). Then one line sums the read, `ci reconcile start: records read`:
// heads_inspected, the heads whose record it read and judged; records_missing, those of them the
// bucket holds no record of; records_uncarried, those whose record exists and carries nothing on
// by itself (cistore's Carriage.Carried, whichever listener the pass runs beside); and complete,
// whether it judged every head. A read of the heads that found none logs that line with every
// count at zero, complete.
//
// The bucket keys a record by the name GitHub gives its repository, in GitHub's letter case, and
// also by a row's own lower-cased spelling where a pass wrote it before a read taught it GitHub's
// name (takeUpHead), while a new process knows no GitHub name yet (githubNames). So where this
// pass's read of the marks read every key (marks.Whole), the start read looks for each head's
// record under every spelling those keys hold of its repository, letter case aside
// (marks.Spellings, cistore's KeySpellings), one read for each until one finds a record that
// carries the head: the head is missing where every one of them misses, or where the keys hold no
// spelling of its repository at all, which then costs no read; its record carries it where one
// found carries it, and carries nothing where none found does. Where the marks were not read
// whole, no spelling is proven, and the read under the row's spelling alone, which is all it
// makes, proves one thing only: a record found there that carries the head carries it, whatever
// another spelling holds. Every other head is left unjudged, one that read missed and one whose
// record found there carries nothing alike, since a record under a spelling it cannot see may
// carry the head. A head left unjudged, one with a read that failed and no record found that
// carries it, one whose repository name GitHub does not allow and one the pass's end left unread
// each leave the read incomplete; the first read that failed is the summary's error.
func (r *Reconciler) readStart(ctx context.Context, writer Writer, heads []unreadHead, c *counts, marks cistore.Marks) {
	r.startRead = true
	var inspected, missing, uncarried int
	var failure error
	for _, head := range heads {
		if r.cutShort(ctx, c) {
			break
		}
		rowOwner, rowName, err := refs.SplitGitHubRepo(head.repo)
		if err != nil {
			continue
		}
		number := strconv.Itoa(head.number)
		var found, carried, failed bool
		read := func(owner, name string) {
			record, err := writer.ReadHead(owner, name, number, head.sha)
			if err != nil {
				failed = true
				if failure == nil {
					failure = err
				}
				return
			}
			if record.Found {
				found = true
				carried = carried || record.Carried
			}
		}
		if marks.Whole {
			for owner, name := range marks.Spellings.Of(rowOwner, rowName) {
				read(owner, name)
				if found && carried {
					break
				}
			}
		} else {
			read(rowOwner, rowName)
		}
		switch {
		case found && carried:
			inspected++
		case !marks.Whole || failed:
			// Unjudged: no spelling is proven, or a read that failed may have missed the record
			// that carries the head or the one that says it has a record at all.
		case found:
			inspected++
			uncarried++
		default:
			inspected++
			missing++
			r.Logger.Info("ci reconcile start: no record for head", "repository", head.repo, "pr", head.number, "sha", head.sha)
		}
	}
	attrs := []any{
		"heads_inspected", inspected,
		"records_missing", missing,
		"records_uncarried", uncarried,
		"complete", inspected == len(heads),
	}
	if failure != nil {
		attrs = append(attrs, "error", failure)
	}
	r.Logger.Info("ci reconcile start: records read", attrs...)
}
