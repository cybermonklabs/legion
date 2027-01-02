package dispatchref

import "strings"

// LocateSpan is what raw, one reference span of a text, names: a `dispatch://` address that
// parses (ParseAddress), held to the bounds the index keys when bounded (InBound), else nothing;
// a page of the dashboard at one of origins (ParsePage), held to the bounds when bounded - a page
// whose block is past them cites the block's document or item while that one's target id fits,
// since the page still opens it; and any other URL as itself, Kind "url", so a post never loses
// an ordinary link.
func LocateSpan(raw string, origins Origins, bounded bool) (Ref, bool) {
	if rest, dispatch := strings.CutPrefix(raw, "dispatch://"); dispatch {
		ref, _, ok := ParseAddress(rest)
		return ref, ok && (!bounded || InBound(ref))
	}
	if ref, _, ok := ParsePage(raw, origins); ok {
		if bounded {
			ref, ok = pageInBound(ref)
		}
		if ok {
			return ref, true
		}
	}
	return Ref{Kind: "url", ID: raw}, true
}

func pageInBound(ref Ref) (Ref, bool) {
	if InBound(ref) {
		return ref, true
	}
	if ref.Kind != "block" {
		return Ref{}, false
	}
	ref.Kind, ref.Block = "artifact", ""
	if ref.Item != "" {
		ref.Kind, ref.Item = ref.Item, ""
	}
	return ref, targetFits(ref)
}
