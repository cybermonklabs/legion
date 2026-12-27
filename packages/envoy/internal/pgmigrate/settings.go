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
	switch {
	case s.word(0) != "set":
		s.settingName(i)
	case s.is(i, "time", "zone"):
		s.admitExpression(i+2, len(s.toks))
	case s.is(i, "session", "authorization"):
		s.admitExpression(i+2, len(s.toks))
	case s.is(i, "role"), s.is(i, "schema"), s.is(i, "names"):
		s.admitExpression(i+1, len(s.toks))
	default:
		if n := s.settingName(i); s.is(n, "to") || s.punct(n, "=") {
			s.admitExpression(n+1, len(s.toks))
		}
	}
	s.emit(NoTable{Head: s.head(), ChangesRole: changesRole, refusal: settingRefusal(how, setting)}, s.all())
}

func (s *stmt) settingAt(i int) string {
	if s.r.placeholderAt(s.toks, i) != "" || i >= len(s.toks) || s.toks[i].kind != sqlWord || s.punct(i+1, ".") {
		return eitherSetting
	}
	return strings.ToLower(s.single(i))
}

func (s *stmt) settingName(i int) int {
	if !s.r.template {
		return i
	}
	if s.r.placeholderAt(s.toks, i) != "" {
		s.account(i, i+1)
	}
	if n := s.name(i); n.ok {
		s.account(n.from, n.to)
		return n.to
	}
	return i
}

func (s *stmt) settingsChange(how string, i int) anySize {
	switch {
	case s.is(i, "reset", "all"):
		return settingRefusal(how+" … reset all", eitherSetting)
	case s.is(i, "reset"):
		s.settingName(i + 1)
		return settingRefusal(how+" … reset", s.settingAt(i+1))
	case s.is(i, "set"):
		if n := s.settingName(i + 1); s.is(n, "to") || s.punct(n, "=") {
			s.admitExpression(n+1, len(s.toks))
		}
		return settingRefusal(how+" … set", s.settingAt(i+1))
	}
	return anySize{}
}

func (s *stmt) alterRole() {
	role := s.name(2)
	if !role.ok {
		s.unclassified()
		return
	}
	s.admitName(role.from, role.to)
	i := role.to
	switch {
	case s.is(1, "group") && (s.is(i, "add", "user") || s.is(i, "drop", "user")):
		if !s.r.template {
			break
		}
		if end := s.roleList(i + 2); end != len(s.toks) {
			s.unexpected(end)
			return
		}
	case s.is(i, "rename", "to"):
		s.admitName(i+2, i+3)
	default:
		if s.is(i, "in") {
			if !s.is(i+1, "database") {
				s.unexpected(i + 1)
				return
			}
			database := s.name(i + 2)
			if !database.ok {
				s.unexpected(i + 2)
				return
			}
			s.admitName(database.from, database.to)
			if i = database.to; !s.is(i, "set") && !s.is(i, "reset") {
				s.unexpected(i)
				return
			}
		}
		if s.r.placeholderAt(s.toks, i) != "" {
			s.unexpected(i)
			return
		}
		if s.r.template && !s.is(i, "set") && !s.is(i, "reset") {
			if end, ok := s.roleOptions(i, false); !ok || end < len(s.toks) {
				s.unexpected(end)
				return
			}
		}
	}
	s.emit(NoTable{Head: s.head(), ChangesRole: true, role: true, refusal: s.settingsChange("an alter role", i)}, s.all())
}

func (s *stmt) roleOptions(i int, create bool) (int, bool) {
	if s.is(i, "with") {
		i++
	}
	for i < len(s.toks) {
		switch {
		case s.is(i, "password"):
			if !s.is(i+1, "null") && !s.roleString(i+1) {
				return i + 1, false
			}
			i += 2
		case s.is(i, "encrypted", "password"), s.is(i, "unencrypted", "password"):
			if !s.roleString(i + 2) {
				return i + 2, false
			}
			i += 3
		case s.is(i, "valid", "until"):
			if !s.roleString(i + 2) {
				return i + 2, false
			}
			i += 3
		case s.is(i, "connection", "limit"):
			if i += 2; s.punct(i, "-") {
				i++
			}
			if i >= len(s.toks) || s.toks[i].kind != sqlNumber {
				return i, false
			}
			s.admitValue(i)
			i++
		case s.is(i, "user"), create && (s.is(i, "role") || s.is(i, "admin")):
			start := i + 1
			if i = s.roleList(start); i == start || s.punct(i-1, ",") {
				return i, false
			}
		case create && (s.is(i, "in", "role") || s.is(i, "in", "group")):
			start := i + 2
			if i = s.roleList(start); i == start || s.punct(i-1, ",") {
				return i, false
			}
		case create && s.is(i, "sysid"):
			if i+1 >= len(s.toks) || s.toks[i+1].kind != sqlNumber {
				return i + 1, false
			}
			s.admitValue(i + 1)
			i += 2
		case s.toks[i].kind == sqlWord && s.toks[i].origin == nil:
			i++
		default:
			return i, false
		}
	}
	return i, true
}

func (s *stmt) roleString(i int) bool {
	if i >= len(s.toks) {
		return false
	}
	if s.literalOrigin(i) {
		s.admitValue(i)
		return true
	}
	return s.toks[i].kind == sqlString || s.toks[i].kind == sqlDollarString
}

func (s *stmt) unexpected(i int) {
	if s.r.placeholderAt(s.toks, i) != "" {
		s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicKeyword})
		return
	}
	s.unclassified()
}

func (s *stmt) alterDatabase() {
	database := s.name(2)
	if !database.ok {
		s.unclassified()
		return
	}
	s.admitName(database.from, database.to)
	i := database.to
	switch {
	case s.r.placeholderAt(s.toks, i) != "":
		s.unexpected(i)
		return
	case s.is(i, "rename", "to"), s.is(i, "owner", "to"), s.is(i, "set", "tablespace"):
		s.admitName(i+2, i+3)
	}
	s.emit(NoTable{Head: s.head(), refusal: s.settingsChange("an alter database", i)}, s.all())
}
