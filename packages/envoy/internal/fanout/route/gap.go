package route

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// Gap is the copy that tells session of gap, under the rights and the change of judge, an entry that holds
// rights. Route calls it where a list's chain broke, and the slice for the gaps that it owes itself. The
// same gap under the same log identity and change has the same Envoy-Message-Id, so a retry is one entry.
func Gap(session string, judge ListEntry, gap native.FanoutGap, logID string) (Copy, error) {
	body, err := gap.Encode()
	if err != nil {
		return Copy{}, err
	}
	return Copy{
		Session:   session,
		Context:   judge.Rights.Context(),
		Kind:      KindGap,
		ListSeq:   firstSeq(&judge),
		Change:    judge.Change,
		MessageID: gapID(session, gap, logID, judge.Change),
		Body:      body,
	}, nil
}

func droppedProjects(prev, next *ListEntry) []string {
	if prev == nil || prev.Rights == nil || next.Rights == nil {
		return nil
	}
	kept := next.Rights.Projects()
	var dropped []string
	for _, project := range prev.Rights.Projects() {
		if !slices.Contains(kept, project) && !slices.Contains(dropped, project) {
			dropped = append(dropped, project)
		}
	}
	slices.Sort(dropped)
	return dropped
}

func projectRemovedCopy(end string, judge, removing *ListEntry, m Message, project string) (Copy, error) {
	body, err := native.RemovalBody{FirstAt: uint64(m.StoredAt / 1e6), OriginProject: project}.Encode()
	if err != nil {
		return Copy{}, err
	}
	return Copy{
		Session:   end,
		Context:   judge.Rights.Context(),
		Kind:      KindProjectRemoved,
		ListSeq:   firstSeq(removing),
		Change:    judge.Change,
		MessageID: projectRemovedID(end, project, removing.WriteID),
		Body:      body,
	}, nil
}
