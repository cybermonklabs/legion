//go:build !race

package api

import (
	"slices"
	"strings"
	"testing"
)

func TestRawCommandSourceRequiresItsReadOnlySession(t *testing.T) {
	const runner = `
func runStatement(ctx any, conn *pgconn.PgConn, s statement, out any) error {
	if err := checkStatement(s.sql); err != nil { return err }
	result := conn.ExecParams(ctx, s.sql, s.values, nil, nil, nil)
	return result
}
func checkStatement(sql string) error {
	scan := asof.Tokens(sql)
	for next := scan.Next(); next.Kind != asof.End; next = scan.Next() {}
	if !scan.Complete() { return fmt.Errorf("delivery audit: cannot read the complete SQL statement") }
	if err := store.CheckTransactionControl(sql); err != nil { return err }
	if asof.LeavesReadOnly(sql) != "" { return fmt.Errorf("delivery audit: the statement sets a transaction mode") }
	return nil
}
func Run(ctx any, databaseURL, script string, variables map[string]string, out any) error {
	statements, err := prepare(script, variables)
	if err != nil { return err }
	if err := pgdsn.Refusal(store.DSNSetting, databaseURL); err != nil { return err }
	conn, err := store.Connect(ctx, databaseURL, applicationName)
	if err != nil { return pgdsn.ConnectError(store.DSNSetting, databaseURL, err) }
	defer conn.Close(ctx)
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil { return fmt.Errorf("open the read-only transaction: %w", err) }
	defer tx.Rollback(ctx)
	for index, statement := range statements {
		if err := runStatement(ctx, conn.PgConn(), statement, out); err != nil {
			return fmt.Errorf("statement %d of %d: %w", index+1, len(statements), err)
		}
	}
	return nil
}`
	for _, row := range []struct {
		name, old, replacement, extra string
		want                          bool
	}{
		{name: "guarded", want: true},
		{name: "other names and messages", old: `	scan := asof.Tokens(sql)
	for next := scan.Next(); next.Kind != asof.End; next = scan.Next() {}
	if !scan.Complete() { return fmt.Errorf("delivery audit: cannot read the complete SQL statement") }`, replacement: `	tokens := asof.Tokens(sql)
	for tok := tokens.Next(); tok.Kind != asof.End; tok = tokens.Next() {}
	if !tokens.Complete() { return fmt.Errorf("incomplete statement") }`, want: true},
		{name: "wrapped statement refusal", old: "if err := checkStatement(s.sql); err != nil { return err }", replacement: `if failed := checkStatement(s.sql); failed != nil { return fmt.Errorf("check: %w", failed) }`, want: true},
		{name: "wrapped control refusal", old: "if err := store.CheckTransactionControl(sql); err != nil { return err }", replacement: `if err := store.CheckTransactionControl(sql); err != nil { return fmt.Errorf("control: %w", err) }`, want: true},
		{name: "named mode", old: `if asof.LeavesReadOnly(sql) != "" { return fmt.Errorf("delivery audit: the statement sets a transaction mode") }`, replacement: `if mode := asof.LeavesReadOnly(sql); mode != "" { return fmt.Errorf("mode %s", mode) }`, want: true},
		{name: "mode refused before control", old: `if err := store.CheckTransactionControl(sql); err != nil { return err }
	if asof.LeavesReadOnly(sql) != "" { return fmt.Errorf("delivery audit: the statement sets a transaction mode") }`, replacement: `if asof.LeavesReadOnly(sql) != "" { return fmt.Errorf("delivery audit: the statement sets a transaction mode") }
	if err := store.CheckTransactionControl(sql); err != nil { return err }`, want: true},
		{name: "control refused before the scan", old: `	scan := asof.Tokens(sql)
	for next := scan.Next(); next.Kind != asof.End; next = scan.Next() {}
	if !scan.Complete() { return fmt.Errorf("delivery audit: cannot read the complete SQL statement") }
	if err := store.CheckTransactionControl(sql); err != nil { return err }`, replacement: `	if err := store.CheckTransactionControl(sql); err != nil { return err }
	scan := asof.Tokens(sql)
	for next := scan.Next(); next.Kind != asof.End; next = scan.Next() {}
	if !scan.Complete() { return fmt.Errorf("delivery audit: cannot read the complete SQL statement") }`, want: true},
		{name: "address refused before preparation", old: `statements, err := prepare(script, variables)
	if err != nil { return err }
	if err := pgdsn.Refusal(store.DSNSetting, databaseURL); err != nil { return err }`, replacement: `if err := pgdsn.Refusal(store.DSNSetting, databaseURL); err != nil { return err }
	statements, err := prepare(script, variables)
	if err != nil { return err }`, want: true},
		{name: "writable begin", old: "AccessMode: pgx.ReadOnly", replacement: "AccessMode: pgx.ReadWrite"},
		{name: "begin options made writable elsewhere", old: "pgx.TxOptions{AccessMode: pgx.ReadOnly}", replacement: "auditOptions", extra: `var auditOptions = pgx.TxOptions{AccessMode: pgx.ReadOnly}
func init() { auditOptions.AccessMode = pgx.ReadWrite }`},
		{name: "begin options made writable by a range value", old: "pgx.TxOptions{AccessMode: pgx.ReadOnly}", replacement: "auditOptions", extra: `var auditOptions = pgx.TxOptions{AccessMode: pgx.ReadOnly}
func init() { for _, auditOptions.AccessMode = range []pgx.TxAccessMode{pgx.ReadWrite} {} }`},
		{name: "begin options made writable by a range key", old: "pgx.TxOptions{AccessMode: pgx.ReadOnly}", replacement: "auditOptions", extra: `var auditOptions = pgx.TxOptions{AccessMode: pgx.ReadOnly}
func init() { for auditOptions.AccessMode = range map[pgx.TxAccessMode]bool{pgx.ReadWrite: true} {} }`},
		{name: "begin options from a call", old: "pgx.TxOptions{AccessMode: pgx.ReadOnly}", replacement: "auditOptions", extra: `var auditOptions = pgx.TxOptions{AccessMode: pgx.ReadOnly}
func init() { auditOptions, _ = chosen() }
func chosen() (pgx.TxOptions, error) { return pgx.TxOptions{AccessMode: pgx.ReadWrite}, nil }`},
		{name: "ended transaction", old: "defer tx.Rollback(ctx)", replacement: "tx.Rollback(ctx)"},
		{name: "rollback in a branch", old: "defer tx.Rollback(ctx)", replacement: `if script == "" { defer tx.Rollback(ctx) }`},
		{name: "transaction handed to a helper", old: "for index, statement := range statements {", replacement: `finish(tx)
	for index, statement := range statements {`, extra: "func finish(tx pgx.Tx) { tx.Rollback(nil) }"},
		{name: "transaction handed over in the call", old: "statement, out); err", replacement: "statement, tx); err"},
		{name: "connection handed over in the call", old: "statement, out); err", replacement: "statement, conn); err"},
		{name: "call hidden in an argument", old: "runStatement(ctx, conn.PgConn()", replacement: "runStatement(finish(ctx), conn.PgConn()", extra: "func finish(ctx any) any { return ctx }"},
		{name: "call hidden in the begin", old: "conn.BeginTx(ctx,", replacement: "conn.BeginTx(finish(ctx),", extra: "func finish(ctx any) any { return ctx }"},
		{name: "call hidden in the deferred rollback", old: "defer tx.Rollback(ctx)", replacement: "defer tx.Rollback(finish(ctx))", extra: "func finish(ctx any) any { return ctx }"},
		{name: "transaction ended through an alias", old: "for index, statement := range statements {", replacement: `other := tx
	other.Rollback(ctx)
	for index, statement := range statements {`},
		{name: "transaction ended through a method value", old: "for index, statement := range statements {", replacement: `end := tx.Rollback
	end(ctx)
	for index, statement := range statements {`},
		{name: "connection handed to a helper", old: "for index, statement := range statements {", replacement: `release(conn)
	for index, statement := range statements {`, extra: "func release(conn *pgx.Conn) { conn.Close(nil) }"},
		{name: "connection closed through a method value", old: "for index, statement := range statements {", replacement: `end := conn.Close
	end(ctx)
	for index, statement := range statements {`},
		{name: "connection never closed", old: `defer conn.Close(ctx)
`, replacement: `
`},
		{name: "begin error ignored", old: `if err != nil { return fmt.Errorf("open the read-only transaction: %w", err) }`, replacement: "_ = err"},
		{name: "begin error cleared before its check", old: `if err != nil { return fmt.Errorf("open the read-only transaction: %w", err) }`, replacement: `err = nil
	if err != nil { return fmt.Errorf("open the read-only transaction: %w", err) }`},
		{name: "begin error cleared in its block", old: `if err != nil { return fmt.Errorf("open the read-only transaction: %w", err) }`, replacement: "if err != nil { err = nil; return err }"},
		{name: "deferred change of the command error", old: "variables map[string]string, out any) error {", replacement: `variables map[string]string, out any) (failed error) {
	defer func() { failed = nil }()`},
		{name: "statement sent after the command returns", old: `	for index, statement := range statements {
		if err := runStatement(ctx, conn.PgConn(), statement, out); err != nil {
			return fmt.Errorf("statement %d of %d: %w", index+1, len(statements), err)
		}
	}`, replacement: `	for _, statement := range statements {
		go runStatement(ctx, conn.PgConn(), statement, out)
	}`},
		{name: "statement error ignored", old: `	for index, statement := range statements {
		if err := runStatement(ctx, conn.PgConn(), statement, out); err != nil {
			return fmt.Errorf("statement %d of %d: %w", index+1, len(statements), err)
		}
	}`, replacement: `	for _, statement := range statements {
		runStatement(ctx, conn.PgConn(), statement, out)
	}`},
		{name: "statements from another source", old: "for index, statement := range statements {", replacement: "for index, statement := range others() {", extra: "func others() []statement { return nil }"},
		{name: "another address connected", old: "store.Connect(ctx, databaseURL,", replacement: "store.Connect(ctx, script,"},
		{name: "address changed before its use", old: "prepare(script, variables)", replacement: "prepare(edit(&databaseURL), variables)", extra: `func edit(url *string) string { *url = "other"; return "" }`},
		{name: "address not refused", old: `if err := pgdsn.Refusal(store.DSNSetting, databaseURL); err != nil { return err }
`, replacement: `
`},
		{name: "ignored refusal", old: "if err := checkStatement(s.sql); err != nil { return err }", replacement: "checkStatement(s.sql)"},
		{name: "check after send", old: `if err := checkStatement(s.sql); err != nil { return err }
	result := conn.ExecParams(ctx, s.sql, s.values, nil, nil, nil)`, replacement: `result := conn.ExecParams(ctx, s.sql, s.values, nil, nil, nil)
	if err := checkStatement(s.sql); err != nil { return err }`},
		{name: "unchecked sql", old: "checkStatement(s.sql)", replacement: `checkStatement("select 1")`},
		{name: "field changed after the check", old: "result := conn.ExecParams(ctx, s.sql, s.values, nil, nil, nil)", replacement: `s.sql = "commit"
	result := conn.ExecParams(ctx, s.sql, s.values, nil, nil, nil)`},
		{name: "field rewritten after the check", old: "result := conn.ExecParams(ctx, s.sql, s.values, nil, nil, nil)", replacement: `s.sql = rewrite(s.sql)
	result := conn.ExecParams(ctx, s.sql, s.values, nil, nil, nil)`, extra: "func rewrite(sql string) string { return sql }"},
		{name: "statement replaced after the check", old: "result := conn.ExecParams(ctx, s.sql, s.values, nil, nil, nil)", replacement: `s = statement{sql: "commit"}
	result := conn.ExecParams(ctx, s.sql, s.values, nil, nil, nil)`},
		{name: "statement changed through its address", old: "result := conn.ExecParams(ctx, s.sql, s.values, nil, nil, nil)", replacement: `changed := &s
	changed.sql = "commit"
	result := conn.ExecParams(ctx, s.sql, s.values, nil, nil, nil)`},
		{name: "statement changed by an argument", old: "ExecParams(ctx, s.sql", replacement: "ExecParams(change(&s), s.sql", extra: `func change(s *statement) any { s.sql = "commit"; return nil }`},
		{name: "second send", old: "return result", replacement: "conn.ExecParams(ctx,s.sql,s.values,nil,nil,nil);return result"},
		{name: "session handed on after the send", old: "return result", replacement: "drain(conn);return result", extra: "func drain(*pgconn.PgConn) {}"},
		{name: "missing text control", old: "store.CheckTransactionControl(sql)", replacement: "store.OtherCheck(sql)"},
		{name: "missing mode refusal", old: "asof.LeavesReadOnly(sql)", replacement: "asof.OtherMode(sql)"},
		{name: "incomplete scan", old: "!scan.Complete()", replacement: "false"},
		{name: "unscanned complete check", old: `	for next := scan.Next(); next.Kind != asof.End; next = scan.Next() {}
	if !scan.Complete() { return fmt.Errorf("delivery audit: cannot read the complete SQL statement") }`, replacement: `	if !scan.Complete() { return fmt.Errorf("delivery audit: cannot read the complete SQL statement") }
	for next := scan.Next(); next.Kind != asof.End; next = scan.Next() {}`},
		{name: "control error cleared", old: "if err := store.CheckTransactionControl(sql); err != nil { return err }", replacement: "if err := store.CheckTransactionControl(sql); err != nil { err = nil; return err }"},
		{name: "early nil", old: `	scan := asof.Tokens(sql)
	for next := scan.Next(); next.Kind != asof.End; next = scan.Next() {}
	if !scan.Complete() { return fmt.Errorf("delivery audit: cannot read the complete SQL statement") }`, replacement: `	if sql == "skip" { return nil }
	scan := asof.Tokens(sql)
	for next := scan.Next(); next.Kind != asof.End; next = scan.Next() {}
	if !scan.Complete() { return fmt.Errorf("delivery audit: cannot read the complete SQL statement") }`},
		{name: "early nil variable", old: `	scan := asof.Tokens(sql)
	for next := scan.Next(); next.Kind != asof.End; next = scan.Next() {}
	if !scan.Complete() { return fmt.Errorf("delivery audit: cannot read the complete SQL statement") }`, replacement: `	var passed error
	if sql != "select 1" { return passed }
	scan := asof.Tokens(sql)
	for next := scan.Next(); next.Kind != asof.End; next = scan.Next() {}
	if !scan.Complete() { return fmt.Errorf("delivery audit: cannot read the complete SQL statement") }`},
		{name: "another check answers", old: `	scan := asof.Tokens(sql)
	for next := scan.Next(); next.Kind != asof.End; next = scan.Next() {}
	if !scan.Complete() { return fmt.Errorf("delivery audit: cannot read the complete SQL statement") }`, replacement: `	if len(sql) > 9 { return checkLong(sql) }
	scan := asof.Tokens(sql)
	for next := scan.Next(); next.Kind != asof.End; next = scan.Next() {}
	if !scan.Complete() { return fmt.Errorf("delivery audit: cannot read the complete SQL statement") }`, extra: "func checkLong(string) error { return nil }"},
		{name: "refusal by an unproved helper", old: "if err := store.CheckTransactionControl(sql); err != nil { return err }", replacement: "if err := store.CheckTransactionControl(sql); err != nil { return checkLong(sql) }", extra: "func checkLong(string) error { return nil }"},
		{name: "deferred change of the check error", old: "func checkStatement(sql string) error {", replacement: `func checkStatement(sql string) (failed error) {
	defer func() { failed = nil }()`},
		{name: "text replaced before the control check", old: "if err := store.CheckTransactionControl(sql); err != nil { return err }", replacement: `sql = "select 1"
	if err := store.CheckTransactionControl(sql); err != nil { return err }`},
		{name: "other session", old: "conn.PgConn(), statement", replacement: "new(pgx.Conn).PgConn(), statement"},
		{name: "opaque runner", old: "func Run(", replacement: `var saved = runStatement
func Run(`},
		{name: "second caller", old: "func Run(", replacement: `func Again(conn *pgconn.PgConn) error { return runStatement(nil, conn, statement{}, nil) }
func Run(`},
	} {
		t.Run(row.name, func(t *testing.T) {
			source := runner
			if row.old != "" {
				if strings.Count(source, row.old) != 1 {
					t.Fatalf("mutation anchor found %d times", strings.Count(source, row.old))
				}
				source = strings.Replace(source, row.old, row.replacement, 1)
			}
			source += "\n" + row.extra
			s := rawCommandFixture(t, source)
			uses := s.rawUses(func(source moduleSource) bool { return source.importPath == guardDispatch+"deliveryaudit" })
			fn := s.named["deliveryaudit.runStatement"]
			if fn == nil {
				t.Fatal("missing script runner")
			}
			var sends []rawUse
			for _, use := range uses {
				if use.direct && s.rawUseOwner(use) == fn && strings.Contains(use.key.target, ".ExecParams") {
					sends = append(sends, use)
				}
			}
			if len(sends) == 0 {
				t.Fatal("no script send was audited")
			}
			reasons := map[rawUseKey]rawUseReason{}
			for _, use := range sends {
				reason := reasons[use.key]
				reason.count++
				reason.reason = "The command checks each statement while its own read-only transaction remains open."
				reason.background = readOnlyCommand
				reasons[use.key] = reason
			}
			findings := s.rawEntryAudit(sends, nil, reasons)
			if got := len(findings) == 0; got != row.want {
				t.Errorf("permitted=%t, want %t: %v", got, row.want, findings)
			}
			if row.want {
				findings = s.rawEntryAudit(sends, map[*lockFunction]bool{fn: true}, reasons)
				if !slices.ContainsFunc(findings, func(d guardDiagnostic) bool {
					return strings.Contains(d.why, "a write handler reaches a direct raw send")
				}) {
					t.Errorf("read-only command reason excused a handler send: %v", findings)
				}
			}
		})
	}
}

func rawCommandFixture(t *testing.T, body string) *writeGuardGraph {
	t.Helper()
	fixture := newRawGraphFixture()
	fixture.add(t, "fmt", `package fmt;func Errorf(format string,args ...any)error{return nil}`, false)
	fixture.add(t, guardPGX+"/pgconn", `package pgconn;type PgConn struct{};func(*PgConn)ExecParams(ctx any,sql string,values [][]byte,a,b,c any)error{return nil}`, false)
	fixture.add(t, guardPGX, `package pgx
import "github.com/jackc/pgx/v5/pgconn"
type Conn struct{};type Tx interface{Rollback(any)error};type TxAccessMode string
const ReadOnly TxAccessMode="read only";const ReadWrite TxAccessMode="read write"
type TxOptions struct{AccessMode TxAccessMode}
func(*Conn)BeginTx(any,TxOptions)(Tx,error){return nil,nil}
func(*Conn)Close(any)error{return nil}
func(*Conn)PgConn()*pgconn.PgConn{return nil}`, false)
	fixture.add(t, guardModule+"pgdsn", `package pgdsn
func Refusal(setting,url string)error{return nil}
func ConnectError(setting,url string,err error)error{return err}`, false)
	fixture.add(t, guardStore, `package store
import "github.com/jackc/pgx/v5"
const DSNSetting="DATABASE_URL"
func Connect(ctx any,url,app string)(*pgx.Conn,error){return nil,nil}
func CheckTransactionControl(sql string)error{return nil}
func OtherCheck(sql string)error{return nil}`, true)
	fixture.add(t, guardDispatch+"asof", `package asof
const End=0;type Token struct{Kind int};type TokenIterator struct{}
func Tokens(sql string)TokenIterator{return TokenIterator{}};func(*TokenIterator)Next()Token{return Token{}}
func(*TokenIterator)Complete()bool{return true};func LeavesReadOnly(sql string)string{return ""}
func OtherMode(sql string)string{return ""}`, true)
	fixture.add(t, guardDispatch+"deliveryaudit", `package deliveryaudit
import "fmt"
import "github.com/jackc/pgx/v5"
import "github.com/jackc/pgx/v5/pgconn"
import "github.com/sjawhar/envoy/pgdsn"
import "github.com/sjawhar/envoy/internal/dispatch/asof"
import "github.com/sjawhar/envoy/internal/dispatch/store"
const applicationName="envoy-dispatch delivery-audit"
type statement struct{sql string;values [][]byte}
func prepare(script string,variables map[string]string)([]statement,error){
	var statements []statement
	for name,value:=range variables{statements=append(statements,statement{sql:script+name,values:[][]byte{[]byte(value)}})}
	return statements,nil
}
`+body, true)
	fixture.add(t, guardServer, `package main`, true)
	fixture.modules.listed[guardServer] = listedPackage{Deps: []string{guardStore, guardDispatch + "asof", guardDispatch + "deliveryaudit"}}
	return makeWriteGuardGraph(newLockGraph(".", fixture.modules, map[string]string{}))
}
