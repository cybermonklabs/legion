package pgmigrate

import "testing"

func TestReadStatementsRefusesAnEmptyClassification(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"drop domain",
		"drop domain if exists",
		"grant select on",
		"do $$ $$",
		"do $$ ; $$",
		"do $$ -- only comment $$",
		"do language sql $$ $$",
	} {
		t.Run(sql, func(t *testing.T) {
			statements, err := ReadStatements(sql)
			if err != nil {
				t.Fatal(err)
			}
			if len(statements) != 1 {
				t.Fatalf("ReadStatements(%q) = %#v, want one Unclassified statement", sql, statements)
			}
			if _, ok := statements[0].(Unclassified); !ok {
				t.Fatalf("ReadStatements(%q) = %#v, want Unclassified", sql, statements)
			}
			if why, _ := AnySizeRefusal(Placed{Statement: statements[0]}); why == "" {
				t.Fatal("an unclassified statement has no any-size refusal")
			}
		})
	}
}

func TestReadPiecesClassifiesControlOnlyBodies(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"do $$ begin null; end $$",
		"do $$ begin raise notice 'fixture'; end $$",
		"do $$ declare n int; begin n := 1; if n = 1 then return; end if; end $$",
		"do $$ begin for n in 1..2 loop if n = 1 then continue; end if; exit; end loop; end $$",
		"do $$ declare n int; begin n := public.ib_control(); end $$",
	} {
		t.Run(sql, func(t *testing.T) {
			reading, err := ReadPieces(sql)
			if err != nil {
				t.Fatal(err)
			}
			if len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil || len(reading.Pieces[0].Placed) != 1 {
				t.Fatalf("ReadPieces(%q) = %#v, want one classified body statement", sql, reading)
			}
			placed := reading.Pieces[0].Placed[0]
			if _, ok := placed.Statement.(DML); !ok || !placed.InBody || placed.Function || placed.Template {
				t.Fatalf("ReadPieces(%q) placed %#v, want an in-body DML statement", sql, placed)
			}
			if why, _ := AnySizeRefusal(placed); why != "" {
				t.Fatalf("control-only body refused: %s", why)
			}
			readsAsLibpgQueryDoes(t, sql)
		})
	}
}

func TestReadPiecesRefusesUnknownWorkInsideAControlBody(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		"begin null; ib_unknown_statement; end",
		"begin raise notice 'fixture'; ib_unknown_statement; end",
		"begin if true then ib_unknown_statement; end if; end",
		"begin truncate only (); end",
		"begin truncate only (public.things) unexpected; end",
	} {
		sql := "do $$ " + body + " $$"
		t.Run(body, func(t *testing.T) {
			reading, err := ReadPieces(sql)
			if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
				t.Fatalf("ReadPieces(%q) = %#v, %v, want one refused classified piece", sql, reading, err)
			}
			placed := reading.Pieces[0].Placed
			if len(placed) != 1 {
				t.Fatalf("ReadPieces(%q) = %#v, want exactly one Unclassified statement", sql, placed)
			}
			if _, ok := placed[0].Statement.(Unclassified); !ok || !placed[0].InBody {
				t.Fatalf("ReadPieces(%q) = %#v, want an in-body Unclassified statement", sql, placed)
			}
			if why, _ := AnySizeRefusal(placed[0]); why == "" {
				t.Fatal("unknown body work has no any-size refusal")
			}
		})
	}
}

func TestReadPlpgsqlIdentifiesKnownControlsWithoutDefaulting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		body        string
		controlOnly bool
	}{
		{body: "begin null; end", controlOnly: true},
		{body: "begin raise notice 'fixture'; end", controlOnly: true},
		{body: "declare n int; begin n := public.ib_control(); end", controlOnly: true},
		{body: "begin null; ib_unknown_statement; end"},
		{body: "begin truncate only (); end"},
		{body: "begin perform 1; end"},
		{body: "begin execute format('select 1'); end"},
		{body: ""},
		{body: "-- no statements"},
		{body: ";"},
		{body: "#variable_conflict use_variable"},
	} {
		t.Run(row.body, func(t *testing.T) {
			var reader statementReader
			controlOnly, err := reader.readPlpgsqlBody(row.body)
			if err != nil {
				t.Fatal(err)
			}
			if controlOnly != row.controlOnly {
				t.Fatalf("readPlpgsqlBody(%q) identifies control-only=%t, want %t", row.body, controlOnly, row.controlOnly)
			}
		})
	}
}

func TestReadPlpgsqlRefusesAnUnplacedControlTail(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		"begin raise notice 'fixture' end",
		"begin null; end <<lost",
		"begin null; <<lost end",
		"begin null; <<lost>> end",
	} {
		t.Run(body, func(t *testing.T) {
			var reader statementReader
			if controlOnly, err := reader.readPlpgsqlBody(body); err == nil || controlOnly {
				t.Fatalf("readPlpgsqlBody(%q) = control-only %t, %v, want an unread-body error", body, controlOnly, err)
			}
		})
	}
}

func TestControlOnlyBodyKeepsItsCallsAndSettingRefusals(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		body    string
		call    string
		refused bool
	}{
		{body: "declare n int; begin n := public.ib_control(); end", call: "ib_control"},
		{body: "begin if public.ib_control() then null; end if; end", call: "ib_control"},
		{body: "begin if set_config('search_path', 's', true) = 's' then null; end if; end", call: "set_config", refused: true},
	} {
		sql := "do $$ " + row.body + " $$"
		t.Run(row.body, func(t *testing.T) {
			reading, err := ReadPieces(sql)
			if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
				t.Fatalf("ReadPieces(%q) = %#v, %v", sql, reading, err)
			}
			piece := reading.Pieces[0]
			var called, classified, refused bool
			for _, call := range piece.ExecutedCalls {
				called = called || call.Name == row.call
			}
			for _, placed := range piece.Placed {
				if _, ok := placed.Statement.(DML); ok {
					classified = true
				}
				why, _ := AnySizeRefusal(placed)
				refused = refused || why != ""
			}
			if !called || !classified || refused != row.refused {
				t.Fatalf("body reading = %#v; want call=%s, classified controls and refusal=%t", piece, row.call, row.refused)
			}
			readsAsLibpgQueryDoes(t, sql)
		})
	}
}

func TestReadPlpgsqlConsumesExactSimpleControlTails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		statement string
		valid     bool
	}{
		{statement: "null", valid: true},
		{statement: "commit", valid: true},
		{statement: "commit and chain", valid: true},
		{statement: "commit and no chain", valid: true},
		{statement: "rollback", valid: true},
		{statement: "rollback and chain", valid: true},
		{statement: "rollback and no chain", valid: true},
		{statement: "close c", valid: true},
		{statement: `close "c"`, valid: true},
		{statement: "null extra"},
		{statement: "commit extra"},
		{statement: "commit and"},
		{statement: "commit and no"},
		{statement: "commit and chain extra"},
		{statement: "rollback extra"},
		{statement: "rollback and no chain extra"},
		{statement: "close"},
		{statement: "close c extra"},
		{statement: "close c.other"},
	} {
		t.Run(row.statement, func(t *testing.T) {
			sql := "do $$ declare c refcursor; begin " + row.statement + "; end $$"
			_, oracleErr := libpgQueryRead(sql)
			if (oracleErr == nil) != row.valid {
				t.Fatalf("libpg_query accepts=%t, want %t: %v", oracleErr == nil, row.valid, oracleErr)
			}
			statements, err := ReadStatements(sql)
			if err != nil || len(statements) != 1 {
				t.Fatalf("ReadStatements = %#v, %v, want one statement", statements, err)
			}
			if row.valid {
				if _, ok := statements[0].(DML); !ok {
					t.Fatalf("valid control reads as %#v, want DML", statements[0])
				}
			} else if _, ok := statements[0].(Unclassified); !ok {
				t.Fatalf("invalid control reads as %#v, want Unclassified", statements[0])
			}
		})
	}
}
