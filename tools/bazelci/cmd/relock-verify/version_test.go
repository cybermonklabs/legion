package main

import "testing"

func TestOrdersVersionsAsDpkgDoes(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"18.7-1.pgdg13+5", "18.8-1.pgdg13+1", -1},
		{"18.10-1", "18.9-1", 1},
		{"1.5.1-3.pgdg13+2", "1.5.1-4.pgdg13+1", -1},
		{"297.pgdg13+1", "297.pgdg13+2", -1},
		{"3.5.4-1~deb13u1", "3.5.4-1", -1},
		{"1.0~rc1-1", "1.0-1", -1},
		{"1:1.0-1", "2.0-1", 1},
		{"1.0a-1", "1.0-1", 1},
		{"1.0+b1-1", "1.0a-1", 1},
		{"1.0-1", "1.0-1", 0},
		{"1.00-1", "1.0-1", 0},
	} {
		if got := compareVersions(c.a, c.b); got != c.want {
			t.Errorf("compareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestBoundsReadTheCommittedVersion(t *testing.T) {
	for _, c := range []struct {
		kind, committed, candidate string
		want                       bool
	}{
		{"major", "18.7-1.pgdg13+5", "18.10-1.pgdg13+1", true},
		{"major", "18.7-1.pgdg13+5", "19.0-1.pgdg13+1", false},
		{"major", "1.0.0-1.pgdg13+1", "1.1.0-1.pgdg13+1", true},
		{"upstream", "1.5.1-3.pgdg13+2", "1.5.1-4.pgdg13+1", true},
		{"upstream", "1.5.1-3.pgdg13+2", "1.6.0-1.pgdg13+1", false},
		{"newest", "297.pgdg13+1", "300.pgdg13+1", true},
	} {
		if got := withinBound(c.kind, c.committed, c.candidate); got != c.want {
			t.Errorf("withinBound(%s, %s, %s) = %v, want %v", c.kind, c.committed, c.candidate, got, c.want)
		}
	}
}
