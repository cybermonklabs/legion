//go:build testhooks && projection_native_parser && linux && !android && cgo

package issues_test

import (
	pgquery "github.com/pganalyze/pg_query_go/v6"
	native "github.com/pganalyze/pg_query_go/v6/parser"
	"google.golang.org/protobuf/proto"

	"github.com/sjawhar/envoy/internal/dispatch/eventidtest"
)

var projectionParser = eventidtest.NewParser[*native.Error](
	native.ParseToJSON,
	native.ParsePlPgSqlToJSON,
	func(sql string) (*pgquery.ScanResult, error) {
		encoded, err := native.ScanToProtobuf(sql)
		if err != nil {
			return nil, err
		}
		result := &pgquery.ScanResult{}
		return result, proto.Unmarshal(encoded, result)
	},
)

func init() {
	walkProjectionSQL = projectionParser.Walk
}
