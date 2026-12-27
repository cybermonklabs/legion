package storetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

var parserTrapped atomic.Bool

func publicCallsIn(sql string) (names []string, err error) {
	if parserTrapped.Load() {
		return nil, errors.New("the SQL parser trapped earlier in this process")
	}
	defer func() {
		if trap := recover(); trap != nil {
			parserTrapped.Store(true)
			names, err = nil, fmt.Errorf("the SQL parser trapped: %v", trap)
		}
	}()
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return nil, err
	}
	eachMessage(tree.ProtoReflect(), func(message protoreflect.Message) {
		call, ok := message.Interface().(*pg_query.FuncCall)
		if !ok {
			return
		}
		parts := call.GetFuncname()
		if last := len(parts) - 1; last == 0 || last > 0 && parts[last-1].GetString_().GetSval() == "public" {
			names = append(names, strings.ToLower(parts[last].GetString_().GetSval()))
		}
	})
	return names, nil
}

func eachMessage(message protoreflect.Message, visit func(protoreflect.Message)) {
	visit(message)
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case field.Kind() != protoreflect.MessageKind:
		case field.IsList():
			list := value.List()
			for index := range list.Len() {
				eachMessage(list.Get(index).Message(), visit)
			}
		default:
			eachMessage(value.Message(), visit)
		}
		return true
	})
}

func callerRunFunctions(ctx context.Context, tx pgx.Tx) (map[string]string, error) {
	rows, err := tx.Query(ctx, `
		select p.proname::text
		from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.prokind in ('f', 'p') and not p.prosecdef
			and not exists (select from pg_depend d
				where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')`)
	if err != nil {
		return nil, fmt.Errorf("read the functions that run with their caller's rights: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the functions that run with their caller's rights: %w", err)
	}
	functions := map[string]string{}
	for _, name := range names {
		functions[strings.ToLower(name)] = name
	}
	return functions, nil
}

func (c checkCatalog) calledIn(sql string) ([]string, error) {
	names, err := publicCallsIn(sql)
	if err != nil {
		return nil, fmt.Errorf("the functions that it calls cannot be read: %w", err)
	}
	var called []string
	for _, name := range names {
		if function, known := c.callerRun[name]; known {
			called = append(called, function)
		}
	}
	return called, nil
}
