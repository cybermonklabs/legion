package main

import (
	"strconv"
	"strings"
)

// debVersion is a Debian version split as dpkg splits it: [epoch:]upstream[-revision].
type debVersion struct {
	epoch    int
	upstream string
	revision string
}

func parseVersion(v string) debVersion {
	var d debVersion
	if colon := strings.IndexByte(v, ':'); colon >= 0 {
		if n, err := strconv.Atoi(v[:colon]); err == nil {
			d.epoch = n
			v = v[colon+1:]
		}
	}
	if dash := strings.LastIndexByte(v, '-'); dash >= 0 {
		d.upstream, d.revision = v[:dash], v[dash+1:]
	} else {
		d.upstream = v
	}
	return d
}

// major is the upstream version's leading number, with no leading zeros.
func (d debVersion) major() string {
	end := 0
	for end < len(d.upstream) && d.upstream[end] >= '0' && d.upstream[end] <= '9' {
		end++
	}
	return strings.TrimLeft(d.upstream[:end], "0")
}

// compareVersions orders two Debian versions as dpkg does (deb-version(7)).
func compareVersions(a, b string) int {
	va, vb := parseVersion(a), parseVersion(b)
	if va.epoch != vb.epoch {
		if va.epoch < vb.epoch {
			return -1
		}
		return 1
	}
	if c := comparePart(va.upstream, vb.upstream); c != 0 {
		return c
	}
	return comparePart(va.revision, vb.revision)
}

// order is a character's weight in the non-digit parts: `~` before the end of a part, the end
// before letters, letters before everything else.
func order(c byte) int {
	switch {
	case c == '~':
		return -1
	case c >= '0' && c <= '9':
		return 0
	case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
		return int(c)
	default:
		return int(c) + 256
	}
}

func comparePart(a, b string) int {
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		for (i < len(a) && (a[i] < '0' || a[i] > '9')) || (j < len(b) && (b[j] < '0' || b[j] > '9')) {
			ca, cb := 0, 0
			if i < len(a) && (a[i] < '0' || a[i] > '9') {
				ca = order(a[i])
			}
			if j < len(b) && (b[j] < '0' || b[j] > '9') {
				cb = order(b[j])
			}
			if ca != cb {
				if ca < cb {
					return -1
				}
				return 1
			}
			i++
			j++
		}
		for i < len(a) && a[i] == '0' {
			i++
		}
		for j < len(b) && b[j] == '0' {
			j++
		}
		first := 0
		for i < len(a) && a[i] >= '0' && a[i] <= '9' && j < len(b) && b[j] >= '0' && b[j] <= '9' {
			if first == 0 {
				first = int(a[i]) - int(b[j])
			}
			i++
			j++
		}
		if i < len(a) && a[i] >= '0' && a[i] <= '9' {
			return 1
		}
		if j < len(b) && b[j] >= '0' && b[j] <= '9' {
			return -1
		}
		if first != 0 {
			if first < 0 {
				return -1
			}
			return 1
		}
	}
	return 0
}
