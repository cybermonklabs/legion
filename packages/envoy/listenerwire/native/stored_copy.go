package native

import "slices"

// ParseStoredCopy reads the headers of a stored entry. known is false for a kind of a later release: the entry can
// then be named and not read. Such an entry needs every number that a message has.
func ParseStoredCopy(lines map[string][]string) (header CopyHeader, known bool, err error) {
	r := readHeaderRecord("copy header", lines, copyHeaderFields)
	named := r.apart()
	kind := named.sessionWord("kind")
	known = named.failed() != nil || slices.Contains(copyKindWords, kind)
	if !known {
		r.fields["kind"] = appendJSONString(nil, CopyKindMessage)
	}
	v := readCopyHeader(r)
	if err := r.failed(); err != nil {
		return CopyHeader{}, false, err
	}
	if !known {
		v.Kind = kind
	}
	return *v, known, nil
}
