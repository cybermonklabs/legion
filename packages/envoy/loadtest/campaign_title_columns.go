package main

import (
	"errors"
	"slices"
	"strings"
)

func checkCampaignTitleColumns(list string) error {
	columns, err := parseTitleCheckAccept(list)
	if err != nil {
		return err
	}
	if len(columns) == 0 {
		return errors.New("-title-check-accept names no column: a copy of production's rows always holds a session's title or folder in people's own text")
	}
	if slices.ContainsFunc(columns, func(c string) bool { return strings.TrimPrefix(c, "public.") == "session_titles.title" }) {
		return errors.New("-title-check-accept names session_titles.title, which the copy itself replaces: a title that stands there is a gap in the scrub, and no list passes it")
	}
	return nil
}
