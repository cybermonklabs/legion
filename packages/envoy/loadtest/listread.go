package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const (
	listPageRows         = 200
	renderedListPageRows = 20
)

func listPageLimit(path string) int {
	_, text, _ := strings.Cut(path, "?")
	query, _ := url.ParseQuery(text)
	for _, member := range strings.Split(query.Get("include"), ",") {
		if member == "text" || member == "blocks" || member == "thread" {
			return renderedListPageRows
		}
	}
	return listPageRows
}

func readList[T any](ctx context.Context, a *api, path string, w who) ([]T, error) {
	join := "?"
	if strings.Contains(path, "?") {
		join = "&"
	}
	rows := []T{}
	for {
		page := path + join + "limit=" + strconv.Itoa(listPageLimit(path)) + "&offset=" + strconv.Itoa(len(rows))
		res := a.callRetry(ctx, http.MethodGet, page, w, nil)
		if res.err != nil || res.status != http.StatusOK {
			return nil, fmt.Errorf("GET %s: %d %s %v, want 200", page, res.status, trunc(res.body), res.err)
		}
		var answer struct {
			Items *[]T `json:"items"`
			Total *int `json:"total"`
		}
		if err := json.Unmarshal(res.body, &answer); err != nil {
			return nil, fmt.Errorf("GET %s: %w", page, err)
		}
		if answer.Items == nil || answer.Total == nil {
			return nil, fmt.Errorf("GET %s: no items and total in %s", page, trunc(res.body))
		}
		rows = append(rows, *answer.Items...)
		if len(rows) >= *answer.Total {
			return rows, nil
		}
		if len(*answer.Items) == 0 {
			return nil, fmt.Errorf("GET %s: the list ends at %d of its %d rows", page, len(rows), *answer.Total)
		}
	}
}

type documentText struct {
	Markdown string `json:"markdown"`
	Token    string `json:"token"`
	Version  int    `json:"version"`
}

func documentTextPath(id string) string {
	return "/api/v2/artifacts/" + url.PathEscape(id) + "?include=text"
}

func readDocumentText(res callResult) (documentText, error) {
	var doc documentText
	if res.err != nil || res.status != http.StatusOK {
		return doc, fmt.Errorf("%d %s %v, want 200", res.status, trunc(res.body), res.err)
	}
	if err := json.Unmarshal(res.body, &doc); err != nil {
		return doc, err
	}
	if doc.Token == "" {
		return doc, errors.New("no document token in " + trunc(res.body))
	}
	return doc, nil
}
