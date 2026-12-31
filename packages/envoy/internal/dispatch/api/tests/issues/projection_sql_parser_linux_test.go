//go:build testhooks && projection_native_parser && linux && !android && cgo

package issues_test

import (
	pgquery "github.com/pganalyze/pg_query_go/v6"
	native "github.com/pganalyze/pg_query_go/v6/parser"
	wasm "github.com/wasilibs/go-pgquery/parser"
	"google.golang.org/protobuf/proto"

	"github.com/sjawhar/envoy/internal/dispatch/eventidtest"
)

var projectionParser = eventidtest.Parser{
	ParseSQL:     readNativeProjectionSQL(native.ParseToJSON),
	ParsePLpgSQL: readNativeProjectionSQL(native.ParsePlPgSqlToJSON),
	Scan: func(sql string) (*pgquery.ScanResult, error) {
		encoded, err := native.ScanToProtobuf(sql)
		if err != nil {
			return nil, projectionParserError(err)
		}
		result := &pgquery.ScanResult{}
		return result, proto.Unmarshal(encoded, result)
	},
}

func walkProjectionSQL(sql string, visitor eventidtest.Visitor) error {
	visitor.DynamicSQL = func(eventidtest.DynamicEvent) error { return nil }
	return projectionParser.Walk(sql, visitor)
}

func readNativeProjectionSQL(parse func(string) (string, error)) func(string) (string, error) {
	return func(sql string) (string, error) {
		tree, err := parse(sql)
		return tree, projectionParserError(err)
	}
}

func projectionParserError(err error) error {
	if parseErr, ok := err.(*native.Error); ok {
		return (*wasm.Error)(parseErr)
	}
	return err
}
