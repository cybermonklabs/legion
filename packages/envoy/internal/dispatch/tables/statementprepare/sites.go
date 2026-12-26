package statementprepare

import (
	"cmp"
	"errors"
	"fmt"
	"go/token"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
)

type siteKey struct {
	module   string
	position token.Position
	holder   tables.Holder
	kind     string
}

func keyOf(site sqlsites.StatementSite) siteKey {
	return siteKey{module: site.Module, position: site.Position, holder: site.Holder, kind: site.Kind}
}

// SiteID identifies a source site without deduplicating equal SQL at different calls.
func SiteID(site sqlsites.StatementSite) string {
	return fmt.Sprintf("module=%s site=%s kind=%s holder=%s %s statement=%q", site.Module, site.Position, site.Kind, site.Holder.Kind, site.Holder.Name, site.Name)
}

func compareSites(a, b sqlsites.StatementSite) int {
	if order := cmp.Compare(a.Module, b.Module); order != 0 {
		return order
	}
	if order := cmp.Compare(a.Position.Filename, b.Position.Filename); order != 0 {
		return order
	}
	if order := cmp.Compare(a.Position.Offset, b.Position.Offset); order != 0 {
		return order
	}
	if order := cmp.Compare(a.Position.Line, b.Position.Line); order != 0 {
		return order
	}
	if order := cmp.Compare(a.Position.Column, b.Position.Column); order != 0 {
		return order
	}
	return cmp.Compare(SiteID(a), SiteID(b))
}

// Compare checks both inventory directions and the exact metadata of each site.
func Compare(expected, prepared []sqlsites.StatementSite) error {
	var failures []error
	index := func(label string, sites []sqlsites.StatementSite) map[siteKey]sqlsites.StatementSite {
		result := make(map[siteKey]sqlsites.StatementSite, len(sites))
		for _, site := range sites {
			key := keyOf(site)
			if _, duplicate := result[key]; duplicate {
				failures = append(failures, fmt.Errorf("duplicate %s site: %s", label, SiteID(site)))
			}
			result[key] = site
		}
		return result
	}
	want, got := index("expected", expected), index("prepared", prepared)
	for _, site := range expected {
		preparedSite, found := got[keyOf(site)]
		switch {
		case !found:
			failures = append(failures, fmt.Errorf("expected site was not prepared: %s SQL=%q", SiteID(site), site.SQL))
		case preparedSite != site:
			failures = append(failures, fmt.Errorf("prepared site metadata differs: %s\nexpected=%+v\nprepared=%+v", SiteID(site), site, preparedSite))
		}
	}
	for _, site := range prepared {
		if _, found := want[keyOf(site)]; !found {
			failures = append(failures, fmt.Errorf("unexpected prepared site: %s SQL=%q", SiteID(site), site.SQL))
		}
	}
	return errors.Join(failures...)
}
