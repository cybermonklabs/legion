package route

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func gapCopy(end string, judge *ListEntry, reason string, since int64, logID string) (Copy, error) {
	gap := native.FanoutGap{Reason: reason, Since: uint64(since / 1e6)}
	body, err := gap.Encode()
	if err != nil {
		return Copy{}, err
	}
	return Copy{
		Session:   end,
		Context:   judge.Rights.Context(),
		Kind:      KindGap,
		ListSeq:   firstSeq(judge),
		Change:    judge.Change,
		MessageID: gapID(end, gap, logID, judge.Change),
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
