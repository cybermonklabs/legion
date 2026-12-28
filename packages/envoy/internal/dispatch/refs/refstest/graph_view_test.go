package refstest

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const graphViewTestSource = ` SELECT refs.from_kind,
    refs.from_id,
    refs.kind,
    refs.to_kind,
    refs.to_id,
    refs.created_at,
    refs.source_seq,
    NULL::text AS dependency_kind
   FROM refs
UNION ALL
 SELECT 'issue'::text AS from_kind,
    issues.key,
    'child_of'::text AS kind,
    'issue'::text AS to_kind,
    issues.parent_key,
    issues.created_at,
    NULL::bigint,
    NULL::text
   FROM issues
  WHERE issues.parent_key IS NOT NULL
UNION ALL
 SELECT edge.from_kind,
    edge.from_id,
    edge.kind,
    edge.to_kind,
    edge.to_id,
    edge.created_at,
    edge.source_seq,
    NULL::text
   FROM ( SELECT DISTINCT ON (tuple.from_id) tuple.from_kind,
            tuple.from_id,
            tuple.kind,
            tuple.to_kind,
            tuple.to_id,
            tuple.at AS created_at,
            tuple.legacy_source_seq AS source_seq
           FROM graph_tuples tuple
          WHERE tuple.kind <> 'can''t ) UNION ALL ( FROM'::text
          ORDER BY tuple.from_id, tuple.seq DESC) edge
     JOIN graph_nodes node ON node.kind = edge.from_kind AND node.id = edge.from_id`

func graphViewTestWrapper(body string) string {
	guard := func(end string) string {
		return `(CURRENT_USER <> 'dispatch_app'::name OR
			CASE ` + end + `_kind WHEN 'issue'::text THEN EXISTS (
				SELECT 1 FROM issues source_row WHERE source_row.key = g.` + end + `_id)
			ELSE true END) AND (CURRENT_USER <> 'dispatch_app'::name OR COALESCE((SELECT true FROM graph_nodes endpoint
			WHERE endpoint.kind = g.` + end + `_kind AND endpoint.id = g.` + end + `_id),
			NOT dispatch_viewer_graph_node_recorded(` + end + `_kind, ` + end + `_id)))`
	}
	return ` SELECT from_kind,
    from_id,
    kind,
    to_kind,
    to_id,
    created_at,
    source_seq,
    "?column?" AS dependency_kind
   FROM (` + strings.ReplaceAll(body, "\n", "\n        ") + `) g
  WHERE ` + guard("from") + ` AND ` + guard("to") + `;`
}

func graphViewTestEveryProjectWrapper(body, reader string) string {
	return strings.ReplaceAll(graphViewTestWrapper(body), "'dispatch_app'::name OR\n\t\t\tCASE ",
		"'dispatch_app'::name OR ( SELECT "+reader+"() AS "+reader+") OR\n\t\t\tCASE ")
}

func graphViewTestKeyedWrapper(body string) string {
	definition := graphViewTestWrapper(body)
	for _, end := range []string{"from", "to"} {
		definition = strings.Replace(definition, `SELECT true FROM graph_nodes endpoint
			WHERE endpoint.kind = g.`+end+`_kind AND endpoint.id = g.`+end+`_id`,
			`SELECT true FROM (SELECT g.`+end+`_kind AS kind, g.`+end+`_id AS id OFFSET 0) endpoint_key
			JOIN graph_nodes endpoint ON endpoint.kind = endpoint_key.kind AND endpoint.id = endpoint_key.id`, 1)
	}
	return definition
}

func graphViewTestPersonWrapper(body, end string, relations ...string) string {
	guard := "'dispatch_app'::name OR COALESCE((SELECT true FROM graph_nodes endpoint\n\t\t\tWHERE endpoint.kind = g." + end + "_kind"
	link := end + "_kind = 'person'::text AND (kind = ANY (ARRAY['" + strings.Join(relations, "'::text, '") + "'::text]))"
	return strings.Replace(graphViewTestWrapper(body), guard, strings.Replace(guard, "OR ", "OR ("+link+") OR ", 1), 1)
}

func TestGraphViewArmsKeepEveryWrappedSource(t *testing.T) {
	t.Parallel()
	want := []GraphViewArm{
		{Table: "refs"},
		{Table: "issues", FromKind: "issue", Kind: "child_of", ToKind: "issue"},
		{Table: "graph_tuples"},
	}
	wrappedBody := strings.NewReplacer(
		"AS dependency_kind", `AS "?column?"`,
		" AS from_kind", "", " AS kind", "", " AS to_kind", "",
	).Replace(graphViewTestSource)
	for name, definition := range map[string]string{
		"bare":             graphViewTestSource + ";\n",
		"wrapped":          graphViewTestWrapper(wrappedBody),
		"every-project":    graphViewTestEveryProjectWrapper(wrappedBody, "dispatch_viewer_reads_every_project"),
		"server-rewritten": graphViewTestWrapper(strings.NewReplacer("'issue'::text", "'issue'::text AS text", "'child_of'::text", "'child_of'::text AS text").Replace(wrappedBody)),
		"keyed":            graphViewTestKeyedWrapper(wrappedBody),
		"person links":     graphViewTestPersonWrapper(wrappedBody, "to", store.PersonLinkKinds...),
		"keyed-addresses": strings.NewReplacer(
			"g.from_kind AS kind", "CASE g.from_kind WHEN 'lens_block'::text THEN 'block'::text ELSE g.from_kind END AS kind",
			"g.to_kind AS kind", "CASE g.to_kind WHEN 'lens_block'::text THEN 'block'::text ELSE g.to_kind END AS kind",
			"g.from_id AS id", "CASE g.from_kind WHEN 'artifact'::text THEN g.from_id ELSE g.from_id END AS id",
		).Replace(graphViewTestKeyedWrapper(wrappedBody)),
	} {
		t.Run(name, func(t *testing.T) {
			if got := ParseGraphViewArms(t, definition); !slices.Equal(got, want) {
				t.Fatalf("read arms %+v, want %+v", got, want)
			}
		})
	}
	extra := strings.ReplaceAll(strings.Split(wrappedBody, "\nUNION ALL\n")[1], "issues", "other_issues")
	for name, added := range map[string]string{"extra source": extra, "duplicate source": extra + "\nUNION ALL\n" + extra} {
		t.Run(name, func(t *testing.T) {
			got := ParseGraphViewArms(t, graphViewTestWrapper(wrappedBody+"\nUNION ALL\n"+added))
			count := 1
			if name == "duplicate source" {
				count = 2
			}
			expected := slices.Clone(want)
			for range count {
				expected = append(expected, GraphViewArm{Table: "other_issues", FromKind: "issue", Kind: "child_of", ToKind: "issue"})
			}
			if !slices.Equal(got, expected) {
				t.Fatalf("read arms %+v, want every source including duplicates: %+v", got, expected)
			}
		})
	}
}

func TestGraphViewArmsRejectUnknownShapes(t *testing.T) {
	t.Parallel()
	wrappedBody := strings.Replace(graphViewTestSource, "AS dependency_kind", `AS "?column?"`, 1)
	wrapped := graphViewTestWrapper(wrappedBody)
	wrapperWhere := strings.LastIndex(wrapped, "\n  WHERE ")
	for name, definition := range map[string]string{
		"missing arm column":     strings.Replace(wrapped, "    refs.source_seq,\n", "", 1),
		"extra arm column":       strings.Replace(wrapped, "    refs.source_seq,", "    refs.source_seq,\n    refs.from_id,", 1),
		"wrong literal alias":    strings.Replace(wrapped, "'issue'::text AS from_kind", "'issue'::text AS kind", 1),
		"wrong column":           strings.Replace(wrapped, "refs.from_kind", "refs.to_kind", 1),
		"computed kind":          strings.Replace(wrapped, "'child_of'::text AS kind", "lower('child_of'::text) AS kind", 1),
		"non-text literal":       strings.Replace(wrapped, "'child_of'::text", "'child_of'::name", 1),
		"missing relation":       strings.Replace(wrapped, "   FROM refs\n", "", 1),
		"distinct union":         strings.Replace(wrapped, "UNION ALL", "UNION", 1),
		"different set":          strings.Replace(wrapped, "UNION ALL", "INTERSECT ALL", 1),
		"nested union source":    strings.Replace(wrapped, "FROM graph_tuples tuple", "FROM (SELECT * FROM graph_tuples UNION ALL SELECT * FROM refs) tuple", 1),
		"reordered projection":   strings.Replace(wrapped, " SELECT from_kind,", " SELECT to_kind,", 1),
		"extra wrapper source":   strings.Replace(wrapped, ") g\n", ") g, refs extra\n", 1),
		"missing guards":         wrapped[:wrapperWhere] + ";",
		"unknown guards":         wrapped[:wrapperWhere] + " WHERE true;",
		"unknown reader":         graphViewTestEveryProjectWrapper(strings.Replace(graphViewTestSource, "AS dependency_kind", `AS "?column?"`, 1), "dispatch_viewer_open"),
		"a person link less":     graphViewTestPersonWrapper(wrappedBody, "to", store.PersonLinkKinds[1:]...),
		"a person link more":     graphViewTestPersonWrapper(wrappedBody, "to", append(slices.Clone(store.PersonLinkKinds), "praised_by")...),
		"person links of a from": graphViewTestPersonWrapper(wrappedBody, "from", store.PersonLinkKinds...),
		"wrong guarded endpoint": strings.Replace(wrapped, "endpoint.id = g.to_id", "endpoint.id = g.from_id", 1),
		"lookup before the role": strings.Replace(wrapped, "CURRENT_USER <> 'dispatch_app'::name OR COALESCE(", "COALESCE(", 1),
		"no presence probe":      strings.Replace(wrapped, "NOT dispatch_viewer_graph_node_recorded(to_kind, to_id)", "true", 1),
		"extra wrapper clause":   strings.TrimSuffix(wrapped, ";") + " LIMIT 1;",
		"extra statement":        wrapped + " SELECT 1;",
		"unclosed wrapper":       strings.Replace(wrapped, ") g\n", " g\n", 1),
		"unterminated literal":   strings.Replace(wrapped, "'child_of'::text", "'child_of::text", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if arms, err := parseGraphViewArms(definition); err == nil {
				t.Fatalf("accepted an unknown graph view shape as %+v", arms)
			}
		})
	}
}

func TestGraphViewArmsRejectMalformedKeyedGuards(t *testing.T) {
	t.Parallel()
	wrapped := graphViewTestKeyedWrapper(strings.Replace(graphViewTestSource, "AS dependency_kind", `AS "?column?"`, 1))
	for name, definition := range map[string]string{
		"wrong endpoint key":  strings.Replace(wrapped, "g.to_id AS id", "g.from_id AS id", 1),
		"wrong endpoint kind": strings.Replace(wrapped, "g.to_kind AS kind", "g.from_kind AS kind", 1),
		"missing key fence":   strings.Replace(wrapped, " AS id OFFSET 0", " AS id", 1),
		"nonzero key offset":  strings.Replace(wrapped, " AS id OFFSET 0", " AS id OFFSET 1", 1),
		"wrong key column":    strings.Replace(wrapped, "endpoint.id = endpoint_key.id", "endpoint.id = endpoint_key.kind", 1),
		"missing id match":    strings.Replace(wrapped, " AND endpoint.id = endpoint_key.id", "", 1),
		"left endpoint join":  strings.Replace(wrapped, "JOIN graph_nodes endpoint", "LEFT JOIN graph_nodes endpoint", 1),
		"filtered key":        strings.Replace(wrapped, " AS id OFFSET 0", " AS id WHERE false OFFSET 0", 1),
		"key reads rows":      strings.Replace(wrapped, " AS id OFFSET 0", " AS id FROM refs OFFSET 0", 1),
		"extra key column":    strings.Replace(wrapped, " AS id OFFSET 0", " AS id, g.kind AS extra OFFSET 0", 1),
		"other schema":        strings.Replace(wrapped, "JOIN graph_nodes endpoint", "JOIN other.graph_nodes endpoint", 1),
		"renamed endpoint":    strings.Replace(wrapped, "JOIN graph_nodes endpoint", "JOIN graph_nodes endpoint(kind, id)", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if arms, err := parseGraphViewArms(definition); err == nil {
				t.Fatalf("accepted a malformed keyed guard as %+v", arms)
			}
		})
	}
}
