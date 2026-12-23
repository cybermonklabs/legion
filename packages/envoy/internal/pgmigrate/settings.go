package pgmigrate

import "strings"

// setting reads a set or a reset: a set [session | local] of a guarded setting (set schema
// among them), a reset of one or a reset all is a NoTable with that refusal.
func (s *stmt) setting() {
	how, i := "a "+s.word(0), 1
	if s.word(0) == "set" && (s.is(i, "local") || s.is(i, "session") && !s.is(i+1, "authorization") && !s.is(i+1, "characteristics")) {
		how += " " + s.word(i)
		i++
	}
	setting := s.settingAt(i)
	switch {
	case s.word(0) == "set" && s.is(i, "schema"):
		setting = "search_path"
	case s.word(0) == "reset" && s.is(i, "all"):
		how, setting = "a reset all", eitherSetting
	}
	s.emit(NoTable{Head: s.head(), refusal: settingRefusal(how, setting)}, s.all())
}

// settingAt is the name of the setting at i, lower case as PostgreSQL reads a setting's name, or
// eitherSetting where a template's placeholder stands for it or the name is not one plain unquoted
// identifier: a quoted name or a qualified one can spell a guarded setting the reader would not
// match.
func (s *stmt) settingAt(i int) string {
	if s.r.placeholderAt(s.toks, i) != "" || i >= len(s.toks) || s.toks[i].kind != sqlWord || s.punct(i+1, ".") {
		return eitherSetting
	}
	return strings.ToLower(s.single(i))
}

// settingsChange is the refusal of an alter role's or an alter database's subcommand from i, how
// being its words: a set or a reset of a guarded setting, a reset all, or a placeholder where the
// subcommand's word or its setting's name goes; else none.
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

// alterRole reads an alter role, user or group: a role's statement, refused where it sets or
// resets a guarded setting, for every database or one.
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
	s.emit(NoTable{Head: s.head(), role: true, refusal: s.settingsChange("an alter role", i)}, s.all())
}

// alterDatabase reads an alter database, refused where it sets or resets a guarded setting.
func (s *stmt) alterDatabase() {
	database := s.name(2)
	if !database.ok {
		s.unclassified()
		return
	}
	s.emit(NoTable{Head: s.head(), refusal: s.settingsChange("an alter database", database.to)}, s.all())
}
