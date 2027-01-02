package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

const mixSearchHeaderFlag = "search-header"

var (
	mixWholeSearches = []string{"GET /api/v1/search", "GET /api/v1/search/results", "GET /api/v2/search-results"}
	mixHeaderName    = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]+$")
	mixOwnHeaders    = []string{"Accept", "Accept-Encoding", "Authorization", "Connection", "Content-Length", "Content-Type", "Cookie", "DPoP", "Host", "If-None-Match",
		"Origin", "Trailer", "Transfer-Encoding", "User-Agent", contracts.DispatchAsksHeader, contracts.IdempotencyKeyHeader, dispatchTreesHeader, identity.UserHeader}
)

type mixSearchHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

func (h mixSearchHeader) String() string {
	if h.Name == "" {
		return ""
	}
	return h.Name + ": " + h.Value
}

func parseMixSearchHeader(text string) (mixSearchHeader, error) {
	name, value, _ := strings.Cut(text, "=")
	switch {
	case !mixHeaderName.MatchString(name):
		return mixSearchHeader{}, fmt.Errorf("it is not NAME=VALUE with a request header's name as NAME")
	case value == "" || strings.TrimSpace(value) != value || strings.ContainsFunc(value, unicode.IsControl):
		return mixSearchHeader{}, fmt.Errorf("the value of %s is not one line of text with no space at its ends", name)
	case slices.ContainsFunc(mixOwnHeaders, func(own string) bool { return strings.EqualFold(own, name) }):
		return mixSearchHeader{}, fmt.Errorf("the replay sets %s itself, or the HTTP client does", name)
	}
	return mixSearchHeader{Name: name, Value: value}, nil
}

func (s *mixSetup) searchHeader(e *mixEntry) mixSearchHeader {
	if !slices.Contains(mixWholeSearches, e.Method+" "+e.Route) {
		return mixSearchHeader{}
	}
	return s.opt.searchHeader
}

func searchHeaderVerdict(h mixSearchHeader) string {
	return fmt.Sprintf("each whole search with the request header `%s`", h)
}
