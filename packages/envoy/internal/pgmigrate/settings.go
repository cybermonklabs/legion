package pgmigrate

import "strings"

type settingClause struct {
	setting  string
	all      bool
	name     span
	value    span
	end      int
	complete bool
}

func (s *stmt) setting() {
	if s.is(0, "set", "constraints") {
		s.noTable()
		return
	}
	how, i := "a "+s.word(0), 1
	if s.word(0) == "set" && (s.is(i, "local") || s.is(i, "session") && !s.is(i+1, "authorization") && !s.is(i+1, "characteristics")) {
		how += " " + s.word(i)
		i++
	}
	var c settingClause
	if s.word(0) == "set" {
		c = s.setRest(i, false)
	} else {
		c = s.resetRest(i)
	}
	s.claimSetting(c)
	setting := c.setting
	switch {
	case c.all:
		how = "a reset all"
	case !c.complete || c.end != len(s.toks):
		setting = eitherSetting
	}
	changesRole := c.all || c.setting == "role" || c.setting == "session_authorization"
	s.emit(NoTable{Head: s.head(), ChangesRole: changesRole, refusal: settingRefusal(how, setting)}, s.all())
}

func (s *stmt) setReset(i int, routine bool) settingClause {
	if s.is(i, "reset") {
		return s.resetRest(i + 1)
	}
	return s.setRest(i+1, routine)
}

func (s *stmt) setRest(i int, routine bool) settingClause {
	clause := func(setting string, words, end int, complete bool) settingClause {
		return settingClause{setting: setting, name: span{i, i + words}, value: span{i + words, end}, end: end, complete: complete}
	}
	special := !s.is(i+1, "to") && !s.punct(i+1, "=") && !s.is(i+1, "from")
	switch {
	case !routine && s.is(i, "transaction") && !s.is(i+1, "snapshot") && special:
		end, ok := s.transactionModes(i + 1)
		return clause("transaction", 1, end, ok)
	case !routine && s.is(i, "session", "characteristics", "as", "transaction"):
		end, ok := s.transactionModes(i + 4)
		return clause("session characteristics", 4, end, ok)
	case s.is(i, "time", "zone"):
		end, ok := s.varList(i+2, true)
		return clause("timezone", 2, end, ok)
	case s.is(i, "session", "authorization"):
		end, ok := i+3, s.is(i+2, "default")
		if !ok {
			end, ok = s.wordOrString(i + 2)
		}
		return clause("session_authorization", 2, end, ok)
	case s.is(i, "transaction", "snapshot"):
		end, ok := s.stringConstant(i + 2)
		return clause("transaction_snapshot", 2, end, ok)
	case s.is(i, "xml", "option"):
		return clause("xmloption", 2, i+3, s.is(i+2, "document") || s.is(i+2, "content"))
	case special && s.is(i, "schema"):
		end, ok := s.stringConstant(i + 1)
		return clause("search_path", 1, end, ok)
	case special && s.is(i, "names"):
		end := i + 1
		if s.is(end, "default") {
			end++
		} else if value, ok := s.stringConstant(end); ok {
			end = value
		}
		return clause("client_encoding", 1, end, true)
	case special && s.is(i, "role"):
		end, ok := s.wordOrString(i + 1)
		return clause("role", 1, end, ok)
	}
	n := s.name(i)
	c := settingClause{setting: eitherSetting, name: n.span(), value: span{n.to, n.to}, end: n.to}
	if !n.ok {
		return c
	}
	c.setting = s.settingAt(i)
	switch {
	case s.is(n.to, "from", "current"):
		c.end, c.complete = n.to+2, true
	case s.is(n.to, "to"), s.punct(n.to, "="):
		c.end, c.complete = s.varList(n.to+1, false)
		c.value = span{n.to + 1, c.end}
	}
	return c
}

func (s *stmt) resetRest(i int) settingClause {
	clause := func(setting string, words int) settingClause {
		return settingClause{setting: setting, name: span{i, i + words}, value: span{i + words, i + words}, end: i + words, complete: true}
	}
	switch {
	case s.is(i, "all"):
		c := clause(eitherSetting, 1)
		c.all = true
		return c
	case s.is(i, "time", "zone"):
		return clause("timezone", 2)
	case s.is(i, "transaction", "isolation", "level"):
		return clause("transaction_isolation", 3)
	case s.is(i, "session", "authorization"):
		return clause("session_authorization", 2)
	}
	n := s.name(i)
	if !n.ok {
		return settingClause{setting: eitherSetting, name: span{i, i}, end: i}
	}
	return clause(s.settingAt(i), n.to-i)
}

func (s *stmt) transactionModes(i int) (int, bool) {
	for {
		next, ok := s.transactionMode(i)
		if !ok {
			return i, false
		}
		i = next
		if s.punct(i, ",") {
			i++
			continue
		}
		if _, more := s.transactionMode(i); !more {
			return i, true
		}
	}
}

func (s *stmt) transactionMode(i int) (int, bool) {
	switch {
	case s.is(i, "isolation", "level", "read", "uncommitted"), s.is(i, "isolation", "level", "read", "committed"),
		s.is(i, "isolation", "level", "repeatable", "read"):
		return i + 4, true
	case s.is(i, "isolation", "level", "serializable"):
		return i + 3, true
	case s.is(i, "read", "only"), s.is(i, "read", "write"), s.is(i, "not", "deferrable"):
		return i + 2, true
	case s.is(i, "deferrable"):
		return i + 1, true
	}
	return i, false
}

func (s *stmt) varList(i int, zone bool) (int, bool) {
	for ; ; i++ {
		if zone && s.is(i, "interval") {
			i++
			if s.punct(i, "(") {
				end, _, complete := s.expressionScope(i, len(s.toks))
				if !complete {
					return end, false
				}
				i = end
			}
			end, complete := s.stringLiteralEnd(i)
			if !complete {
				return end, false
			}
			i = end
			if s.is(i, "hour") || s.is(i, "minute") {
				i++
				if s.is(i, "to", "minute") {
					i += 2
				}
			}
		} else {
			if s.punct(i, "+") || s.punct(i, "-") {
				i++
			}
			if i >= len(s.toks) {
				return i, false
			}
			switch s.toks[i].kind {
			case sqlWord, sqlQuotedIdentifier, sqlNumber:
				i++
			case sqlString, sqlDollarString, sqlUnicodeEscape:
				end, complete := s.stringLiteralEnd(i)
				if !complete {
					return end, false
				}
				i = end
			default:
				return i, false
			}
		}
		if !s.punct(i, ",") {
			return i, true
		}
	}
}

func (s *stmt) stringConstant(i int) (int, bool) {
	if s.literalOrigin(i) {
		return i + 1, true
	}
	return s.stringLiteralEnd(i)
}

func (s *stmt) wordOrString(i int) (int, bool) {
	if end, ok := s.stringConstant(i); ok {
		return end, true
	}
	if i < len(s.toks) && isNamePart(s.toks[i].kind) && !reservedName(s.sql, s.toks, i) {
		return i + 1, true
	}
	return i, false
}

func (s *stmt) claimSetting(c settingClause) {
	if !s.r.template {
		return
	}
	s.account(c.name.from, c.name.to)
	if c.complete {
		s.admitExpression(c.value.from, c.value.to)
	}
}

func (s *stmt) settingAt(i int) string {
	if s.r.placeholderAt(s.toks, i) != "" || i >= len(s.toks) || s.toks[i].kind != sqlWord || s.punct(i+1, ".") {
		return eitherSetting
	}
	return strings.ToLower(s.single(i))
}

func (s *stmt) settingsChange(how string, i int) anySize {
	if !s.is(i, "set") && !s.is(i, "reset") {
		return anySize{}
	}
	how += " … " + s.word(i)
	c := s.setReset(i, false)
	s.claimSetting(c)
	switch {
	case c.all:
		return settingRefusal(how+" all", eitherSetting)
	case !c.complete || c.end != len(s.toks):
		return settingRefusal(how, eitherSetting)
	}
	return settingRefusal(how, c.setting)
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

var roleOptionWords = wordSet(`superuser nosuperuser createrole nocreaterole createdb nocreatedb login nologin
	replication noreplication bypassrls nobypassrls inherit noinherit createuser nocreateuser`)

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
		case roleOptionWords[s.word(i)]:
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
		s.noTable()
		return
	}
	s.emit(NoTable{Head: s.head(), refusal: s.settingsChange("an alter database", i)}, s.all())
}
