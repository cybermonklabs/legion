package capabilitycensus

import (
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
)

func (w *writesWalk) judgeStatements() {
	for _, statement := range w.statements {
		for _, reading := range w.readings(statement) {
			w.judgeStatement(statement, reading)
		}
	}
}

type reading struct {
	fn     *node
	at     place
	onTx   bool
	text   string
	known  bool
	texts  []string
	callee *node
	arg    int
	param  bool
	holder *node
}

func (w *writesWalk) readings(statement writeStatement) []reading {
	type state struct {
		fn, named, callee, holder *node
		recv, sql, arg            int
		text                      string
		known                     bool
		texts                     string
		at                        place
	}
	var out []reading
	end := func(s state) {
		var texts []string
		if s.texts != "" {
			texts = strings.Split(s.texts, "\n")
		}
		out = append(out, reading{fn: s.named, at: s.at, onTx: s.recv == onTx, text: s.text, known: s.known && s.sql < 0, texts: texts, callee: s.callee,
			arg: s.arg, param: s.sql >= 0, holder: s.holder})
	}
	seen := map[state]bool{}
	queue := []state{{fn: statement.fn, named: statement.fn, recv: statement.recv, sql: statement.sql, arg: -1, text: statement.text, known: statement.known,
		texts: strings.Join(statement.texts, "\n"), at: statement.at}}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		if seen[s] {
			continue
		}
		seen[s] = true
		if s.recv < 0 && s.sql < 0 {
			end(s)
			continue
		}
		sites := w.sites[s.fn]
		if len(sites) == 0 {
			if s.recv >= 0 {
				s.recv = onOther
			}
			end(s)
			continue
		}
		for _, site := range sites {
			next := s
			next.fn = site.caller
			if site.passed {
				if next.recv >= 0 {
					next.recv = onOther
				}
				if s.sql >= 0 {
					next.holder = site.caller
				}
				end(next)
				continue
			}
			if s.recv >= 0 {
				switch arg, ok := w.arg(site, s.recv); {
				case !ok:
					next.recv = onOther
				case arg.tx:
					next.recv = onTx
				case arg.param >= 0:
					next.recv = arg.param
				default:
					next.recv = onOther
				}
			}
			if s.sql >= 0 {
				arg, ok := w.arg(site, s.sql)
				next.named, next.at, next.callee, next.arg = site.caller, site.at, s.fn, s.sql+site.shift
				switch {
				case !ok:
					next.sql, next.text, next.known, next.texts = -1, "", false, ""
				case arg.param >= 0:
					next.sql = arg.param
				default:
					next.sql, next.text, next.known, next.texts = -1, arg.text, arg.known, strings.Join(arg.texts, "\n")
				}
			}
			queue = append(queue, next)
		}
	}
	return out
}

func (w *writesWalk) judgeStatement(statement writeStatement, at reading) {
	switch statement.kind {
	case sendsBatch:
		return
	case begins:
		if !statement.admitted && !w.admits(statement, at, "", nil, nil) {
			w.report(at.fn, at.at, "it begins a transaction beside the capability route's own read-only one, whose commit can write", "read on the check's transaction")
		}
		return
	case commits:
		if !w.admits(statement, at, "", nil, nil) {
			w.report(at.fn, at.at, "it commits a transaction, which on the check's transaction would end its read-only mode and anywhere else writes",
				"the capability route ends its transaction with a rollback alone")
		}
		return
	case rollsBack:
		if !at.onTx && !w.admits(statement, at, "", nil, nil) {
			w.report(at.fn, at.at, "it rolls back a transaction other than the check's read-only one, which the capability route alone begins",
				"read on the check's transaction")
		}
		return
	case copies:
		if w.mode.holds() {
			w.items[at.fn.name+" writes copy"]++
			return
		}
		where := "off the check's read-only transaction"
		if at.onTx {
			where = "on the check's read-only transaction, which still lets it copy into a temporary table, and the census does not read the table it names"
		}
		w.report(at.fn, at.at, "it copies rows into a table "+where, "the capability route writes nothing, so move the copy out of the judge's path")
		return
	}
	switch {
	case at.known:
		w.judgeText(statement, at, uncommented(at.text))
	case len(at.texts) > 0:
		for _, text := range at.texts {
			w.judgeText(statement, at, uncommented(text))
		}
	case w.mode.holds():
		w.items[at.fn.name+writesUnread]++
	default:
		w.unread(statement, at)
	}
}

func (w *writesWalk) judgeText(statement writeStatement, at reading, text string) {
	if w.mode.holds() {
		read, relations := w.readSQL(text), w.relations(text)
		switch {
		case runtimeTable(at.fn, text), relations.unnamed, read.unread != "":
			w.items[at.fn.name+writesUnread]++
		case relations.parsed:
			for _, table := range relations.writes {
				w.items[at.fn.name+" writes "+table]++
			}
		case keyedwrite.Writes(text) || scannedWrite(text):
			w.items[at.fn.name+writesUnread]++
		}
		return
	}
	w.judgeRead(statement, at, strconv.Quote(text), text, w.readSQL(text))
}

const (
	unprovenFault  = "which the census cannot show changes nothing outside the statement's transaction, as a call such as pg_current_xact_id's or setseed's does"
	unprovenAdvice = "the capability route changes nothing, so call only a built-in readOnlyBuiltins names, with why it changes nothing, or a function " +
		"of readOnlyFunctions, which the census proves from the migrations"
)

func (w *writesWalk) judgeRead(statement writeStatement, at reading, what, text string, read sqlRead) bool {
	effects, writes := read.effects(), keyedwrite.Writes(text)
	named := "; a statement of the caller resolution passes only where its entry of Census.Resolution names each of " + strings.Join(effects, ", ")
	fault, advice := "", ""
	switch unproven := read.unprovenCalls(); {
	case read.unread != "":
		fault, advice = "it sends "+what+", "+read.unread+", so the census cannot tell the functions it calls, which can take a lock or write on any transaction",
			"send SQL the scanner reads, with block comments alone"
	case len(unproven) > 0:
		fault, advice = "it sends "+what+", which calls "+strings.Join(unproven, ", ")+", "+unprovenFault, unprovenAdvice
	case (len(effects) > 0 || writes || at.onTx && !read.readOnly) && w.admitsRead(statement, at, text, read, effects, writes):
	case len(read.control) > 0:
		fault, advice = "it sends "+what+", which begins or ends a transaction", "a commit would end the check's read-only mode, and the capability route "+
			"begins and ends its own transaction alone"+named
	case len(effects) > 0:
		fault, advice = "it sends "+what+", which takes a lock, notifies, moves a sequence or sets the session, as a read-only transaction still lets it",
			"a judge takes no lock and changes nothing another transaction sees"+named
	case at.onTx:
		if !read.readOnly {
			fault, advice = "it sends "+what+", which is neither a read nor DDL, so the check's read-only transaction can run it", "a write reaches "+
				"a temporary table, which a name with no schema can be, and a set, a prepare or a listen changes what the check's later statements read or outlives "+
				"the check on its connection: send only reads there"
		}
	case writes:
		fault, advice = "it sends "+what+", a write off the check's read-only transaction", "the capability route writes nothing, so read on the check's "+
			"transaction, or move the write out of the judge's path; only the caller resolution's writes Census.Resolution names pass, reached from the handler alone"
	case read.reads:
	default:
		fault, advice = "it sends "+what+", which is neither a read nor a write the census reads", "the capability route reads alone"
	}
	if fault != "" {
		w.report(at.fn, at.at, fault, advice)
	}
	return fault != ""
}

func (w *writesWalk) admitsRead(statement writeStatement, at reading, text string, read sqlRead, effects []string, writes bool) bool {
	if !writes {
		return read.reads && w.admits(statement, at, "", nil, effects)
	}
	relations := w.relations(text)
	return !runtimeTable(at.fn, text) && relations.table != "" && w.admits(statement, at, relations.table, relations.columns, effects)
}

func (w *writesWalk) readSQL(text string) sqlRead {
	read, ok := w.scanned[text]
	if !ok {
		read = scanSQL(text, w.table.ReadFunctions)
		w.scanned[text] = read
	}
	return w.throughViews(read)
}

func (w *writesWalk) throughViews(read sqlRead) sqlRead {
	var through []string
	for _, name := range read.names {
		for _, call := range w.table.Views[name] {
			through = append(through, call+" (through the view "+name+")")
		}
	}
	if len(through) > 0 {
		read.unproven = append(slices.Clone(read.unproven), through...)
	}
	return read
}

func (w *writesWalk) relations(text string) sqlRelations {
	read, ok := w.c.written.parsed[text]
	if !ok {
		read = relationsOf(text)
		w.c.written.parsed[text] = read
	}
	return read
}

func resolutionTable(write ResolutionWrite) string {
	if schema, name, qualified := strings.Cut(write.Table, "."); qualified {
		return tableName(schema, name)
	}
	return write.Table
}

var postgresMajors = []string{"16", "17", "18"}

var readOnlyBuiltins = map[string]string{
	"array_agg":                 "an aggregate: its rows' values gathered into one array",
	"array_append":              "its array argument with its second argument added at its end",
	"array_fill":                "an array of its value repeated to the dimensions it names",
	"array_length":              "the length of one dimension of its array argument, computed from the array alone",
	"array_position":            "the position of a value's first occurrence in its array argument, or null",
	"array_remove":              "its array argument less each element equal to its second argument",
	"array_to_string":           "the elements of its array argument joined into one text by the delimiter",
	"ascii":                     "the code of its text argument's first character",
	"bool_and":                  "an aggregate: whether every one of its rows' values is true",
	"bool_or":                   "an aggregate: whether any of its rows' values is true",
	"btrim":                     "its text argument less the longest run of the given characters, or of spaces, at its start and its end",
	"cardinality":               "the count of an array's elements, computed from the array alone",
	"ceil":                      "the least integer not less than its numeric argument",
	"clock_timestamp":           "the current time, read from the clock as the call runs",
	"concat_ws":                 "its arguments but the first joined into one text by the first, nulls left out",
	"convert_from":              "its byte string argument read as text in the encoding its second argument names",
	"convert_to":                "its text argument as bytes in the encoding its second argument names",
	"count":                     "an aggregate: the count of its rows, or of its argument's non-null values",
	"current_database":          "the name of the database the session is connected to, which it reads",
	"current_schema":            "the first schema of the session's search path, which it reads",
	"current_setting":           "the value of the run-time setting its argument names, which it reads",
	"decode":                    "the bytes its text argument spells in the encoding its second argument names",
	"encode":                    "its byte string argument spelled as text in the encoding its second argument names",
	"floor":                     "the greatest integer not greater than its numeric argument",
	"format":                    "its format argument with its other arguments put in, as text",
	"gen_random_uuid":           "a version 4 UUID from the strong random source, which keeps no state a later call or session reads",
	"generate_series":           "the rows of a series of values from a start to a stop by a step, computed from its arguments alone",
	"get_byte":                  "the byte at an offset of its byte string argument",
	"has_table_privilege":       "whether a role holds a privilege on a table, read from the catalogs",
	"hashtext":                  "the 32-bit hash of its text argument, computed from it alone: pg_proc.dat declares it immutable, and no page of the documentation lists it",
	"hashtextextended":          "the 64-bit hash of its text argument with a seed, computed from them alone: pg_proc.dat declares it immutable",
	"int8range":                 "a range of bigint of its bounds",
	"json_agg":                  "an aggregate: its rows' values gathered into one json array",
	"json_build_object":         "a json object of its arguments' keys and values",
	"json_to_recordset":         "the rows of a json array of objects, as records of the columns its column list names",
	"json_typeof":               "the type of its json argument's top-level value, as text",
	"jsonb_agg":                 "an aggregate: its rows' values gathered into one jsonb array",
	"jsonb_array_elements":      "the rows of a jsonb array's elements",
	"jsonb_array_elements_text": "the rows of a jsonb array's elements, as text",
	"jsonb_array_length":        "the count of a jsonb array's elements",
	"jsonb_build_array":         "a jsonb array of its arguments",
	"jsonb_build_object":        "a jsonb object of its arguments' keys and values",
	"jsonb_each":                "the rows of a jsonb object's top-level keys and values",
	"jsonb_object_agg":          "an aggregate: its rows' keys and values gathered into one jsonb object",
	"jsonb_object_keys":         "the rows of a jsonb object's top-level keys",
	"jsonb_path_exists":         "whether a jsonb path matches its jsonb argument",
	"jsonb_path_query_array":    "the items a jsonb path matches in its jsonb argument, as an array",
	"jsonb_set":                 "its jsonb argument with the value at a path replaced, as a new value",
	"jsonb_to_recordset":        "the rows of a jsonb array of objects, as records of the columns its column list names",
	"jsonb_typeof":              "the type of its jsonb argument's top-level value, as text",
	"lag":                       "a window function: a value of an earlier row of its window",
	"left":                      "the first characters of its text argument, as many as its count, or all but the last where the count is negative",
	"length": "the length of its argument, computed from it alone: a text's characters, a byte or a bit string's bytes or bits, a geometric " +
		"value's length, a tsvector's lexemes",
	"lower":                                "its text argument in lower case",
	"ltrim":                                "its text argument less the longest run of the given characters, or of spaces, at its start",
	"make_interval":                        "an interval of its arguments' parts",
	"max":                                  "an aggregate: the greatest of its rows' values",
	"md5":                                  "the MD5 hash of its argument, as hex text",
	"min":                                  "an aggregate: the least of its rows' values",
	"now":                                  "the start time of the statement's transaction, which it reads",
	"numnode":                              "the count of the lexemes and operators of its tsquery argument",
	"octet_length":                         "the count of its argument's bytes",
	"percentile_disc":                      "an ordered-set aggregate: the first of its rows' values whose position in the order reaches the fraction",
	"pg_backend_pid":                       "the process id of the session's server process, which it reads",
	"pg_char_to_encoding":                  "the number of the encoding its argument names, computed from the name",
	"pg_column_toast_chunk_id":             "the id of the TOAST chunk that holds a stored value, or null, which it reads",
	"pg_current_snapshot":                  "the transaction's current snapshot, which it reads",
	"pg_current_wal_insert_lsn":            "the write-ahead log's current insert position, which it reads",
	"pg_database_collation_actual_version": "the version of a database's collation as the operating system's library gives it, which it reads",
	"pg_encoding_to_char":                  "the name of the encoding its number numbers, computed from the number",
	"pg_get_constraintdef":                 "the definition of a constraint, read from the catalogs and written as text",
	"pg_get_expr":                          "an expression the catalogs keep, written as text",
	"pg_get_indexdef":                      "the definition of an index, read from the catalogs and written as text",
	"pg_has_role":                          "whether a role holds a privilege of another role, read from the catalogs",
	"pg_input_is_valid": "whether its text argument is valid input for the type its second argument names, read by that type's input function in " +
		"its soft-error mode: a built-in type's or an extension's (migrationExtensions), each of which computes from the text, or a domain's, " +
		"whose check the migrations hold to what provenCall proves (TestViewCallsAreTheMigrations)",
	"pg_relation_size":         "the bytes the files of one fork of a relation take on disk, which it reads",
	"pg_size_bytes":            "the bytes a size written in human units stands for, computed from the text",
	"pg_total_relation_size":   "the bytes a table's files, its indexes' and its TOAST table's take on disk, which it reads",
	"pg_visible_in_snapshot":   "whether a transaction id is visible in a snapshot, computed from them alone",
	"pg_wal_lsn_diff":          "the bytes between two write-ahead log positions",
	"pg_xact_status":           "the commit status of a recent transaction id, read from the commit log",
	"phraseto_tsquery":         "a tsquery of its text's words in order, read with the text search configuration",
	"plainto_tsquery":          "a tsquery of its text's words, read with the text search configuration",
	"power":                    "its first argument raised to its second",
	"querytree":                "the part of its tsquery argument an index can search, as text",
	"quote_ident":              "its text argument quoted as an identifier where it needs quotes",
	"quote_literal":            "its argument quoted as a string literal",
	"regexp_match":             "the substrings of the first match of a pattern in its text argument",
	"regexp_matches":           "the rows of the substrings of each match of a pattern in its text argument",
	"regexp_replace":           "its text argument with the matches of a pattern replaced",
	"regexp_split_to_table":    "the rows of its text argument split at the matches of a pattern",
	"replace":                  "its text argument with each occurrence of a substring replaced",
	"round":                    "its numeric argument rounded to its count of decimal places",
	"row_number":               "a window function: its row's number in its window",
	"setweight":                "its tsvector argument with the weight of each lexeme set",
	"sha256":                   "the SHA-256 hash of its byte string argument",
	"split_part":               "the field of its text argument between the occurrences of a delimiter the count names",
	"starts_with":              "whether its first text argument starts with its second",
	"statement_timestamp":      "the start time of the current statement, which it reads",
	"string_agg":               "an aggregate: its rows' values joined into one text by the delimiter",
	"string_to_array":          "its text argument split at each occurrence of the delimiter, as an array",
	"strpos":                   "the position of a substring in its text argument, or zero",
	"substr":                   "the part of its text or byte string argument from a start, for a count",
	"substring":                "the part of its text, byte or bit string argument from a start, for a count, or the match of a pattern",
	"sum":                      "an aggregate: the sum of its rows' values",
	"to_char":                  "its time stamp, interval or number argument as text by its format argument, read with the session's locale settings",
	"to_jsonb":                 "its argument as jsonb",
	"to_regclass":              "the relation its text names in the session's search path, or null, read from the catalogs",
	"to_tsvector":              "a tsvector of its text's lexemes, read with the text search configuration",
	"translate":                "its text argument with each character of its second argument replaced by the one at its place in the third",
	"trunc":                    "its numeric argument truncated toward zero, to its count of decimal places",
	"ts_debug":                 "the rows of the tokens its text parses into and the dictionaries that read each, read with the text search configuration",
	"tsvector_to_array":        "the lexemes of its tsvector argument, as an array",
	"txid_current_if_assigned": "the transaction's id where it holds one already, or null: it assigns none",
	"unnest":                   "the rows of its array arguments' elements",
	"upper":                    "its text argument in upper case",
	"websearch_to_tsquery":     "a tsquery of its text read as a web search, read with the text search configuration",
}

var viewCalls = map[string][]string{
	"ci_lane_serving": {}, "ci_receipt_uncovered": {}, "ci_repair_needs": {}, "graph_edges": {},
	"merge_window_current_file_lists": {}, "pull_request_serving_window_checks": {},
}

var readOnlyFunctions = []string{
	"artifact_review_carried_version", "artifact_review_named_version", "artifact_version_search", "artifact_version_text_sha256", "ask_search_suffix",
	"asks_approved_review_identity_readable", "backlink_ask_of_part", "block_id_key", "block_pointer_targets", "block_ref_listed",
	"check_states_issue_repo", "ci_evidence_repository_id", "ci_suite_current", "ci_suite_newest_attempt", "ci_suite_short",
	"ci_window_evidence_current", "ci_window_evidence_stamp", "decisions_documents", "issue_embedding_spec", "issue_embedding_text",
	"meaning_vectors_owner", "meaning_vectors_partition_name", "merge_bot_claim_candidates", "merge_bot_claimed_heads", "merge_bot_claimed_issue",
	"merge_bot_linked_issue", "owner_lock_fleet_read", "pull_request_head_in_repo", "pull_request_heads_moves_to", "search_coverage_issue_inputs",
	"search_document_text", "search_items_bm25_config", "search_items_bm25_min_bytes", "search_text", "session_clause_visible", "session_content_visible",
	"user_threads_login",
}

func runtimeTable(fn *node, text string) bool {
	if fn == nil || fn.fn == nil {
		return false
	}
	for _, write := range fn.fn.Function.RuntimeWrites {
		rest, _, _ := strings.Cut(write.Rest, "{")
		if strings.Contains(text, sqltext.Collapse(write.Verb+" "+rest)) {
			return true
		}
	}
	return false
}

func (w *writesWalk) admits(statement writeStatement, at reading, table string, columns, takes []string) bool {
	if w.mode.holds() {
		return false
	}
	for index, entry := range w.table.Resolution {
		if entry.Site != statement.key || resolutionTable(entry) != table || !slices.Equal(entry.Columns, columns) || !slices.Equal(entry.Takes, takes) {
			continue
		}
		if w.judged[statement.fn] || w.judged[at.fn] {
			w.resolved[index] = w.resolved[index] || w.fromHandler(at.fn, map[*node]bool{})
			return false
		}
		w.resolved[index] = true
		return true
	}
	return false
}

func (w *writesWalk) fromHandler(n *node, seen map[*node]bool) bool {
	if !w.judged[n] {
		return w.reached[n]
	}
	if seen[n] || n == w.c.apiNode(judgeStepName) || slices.Contains(w.judges, n) || slices.Contains(w.reads, n) {
		return false
	}
	seen[n] = true
	return slices.ContainsFunc(w.sites[n], func(site writeSite) bool { return w.fromHandler(site.caller, seen) })
}

func (entry ResolutionWrite) writes() string {
	writes := "nothing"
	if entry.Table != "" {
		writes = entry.Table + " (" + strings.Join(entry.Columns, ", ") + ")"
	}
	if len(entry.Takes) > 0 {
		writes += " and takes " + strings.Join(entry.Takes, ", ")
	}
	return writes
}
