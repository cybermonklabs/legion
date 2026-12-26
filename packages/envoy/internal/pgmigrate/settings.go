package pgmigrate

import "strings"

func (s *stmt) setting() {
	how, i := "a "+s.word(0), 1
	if s.word(0) == "set" && (s.is(i, "local") || s.is(i, "session") && !s.is(i+1, "authorization") && !s.is(i+1, "characteristics")) {
		how += " " + s.word(i)
		i++
	}
	setting := s.settingAt(i)
	changesRole := setting == "role" || setting == "session_authorization" || s.is(i, "session", "authorization")
	switch {
	case s.word(0) == "set" && s.is(i, "schema"):
		setting = "search_path"
	case s.word(0) == "reset" && s.is(i, "all"):
		how, setting, changesRole = "a reset all", eitherSetting, true
	}
	s.emit(NoTable{Head: s.head(), ChangesRole: changesRole, refusal: settingRefusal(how, setting)}, s.all())
}

func (s *stmt) settingAt(i int) string {
	if s.r.placeholderAt(s.toks, i) != "" || i >= len(s.toks) || s.toks[i].kind != sqlWord || s.punct(i+1, ".") {
		return eitherSetting
	}
	return strings.ToLower(s.single(i))
}

func (s *stmt) settingsChange(how string, i int) anySize {
	switch {
	case s.r.placeholderAt(s.toks, i) != "":
		return settingRefusal(how, eitherSetting)
	case s.is(i, "reset", "all"):
		return settingRefusal(how+" … reset all", eitherSetting)
	case s.is(i, "set"), s.is(i, "reset"):
		return settingRefusal(how+" … "+s.word(i), s.settingAt(i+1))
	}
	return anySize{}
}

func (s *stmt) alterRole() {
	role := s.name(2)
	if !role.ok {
		s.unclassified()
		return
	}
	i := role.to
	if s.is(i, "in", "database") {
		i += 3
	}
	s.emit(NoTable{Head: s.head(), ChangesRole: true, role: true, refusal: s.settingsChange("an alter role", i)}, s.all())
}

func (s *stmt) alterDatabase() {
	database := s.name(2)
	if !database.ok {
		s.unclassified()
		return
	}
	s.emit(NoTable{Head: s.head(), refusal: s.settingsChange("an alter database", database.to)}, s.all())
}
