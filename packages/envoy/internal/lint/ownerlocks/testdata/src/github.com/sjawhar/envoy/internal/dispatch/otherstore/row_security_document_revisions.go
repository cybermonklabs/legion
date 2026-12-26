package otherstore

import "strings"

func documentRevisionBumpSQL(source string) string {
	return strings.Replace(source, "  -- bump:probe", "  perform 1 from public.artifacts source where source.id = $1 for key share;\n  -- bump:probe", 1) // want `^ownerlocks: the statement in documentRevisionBumpSQL takes a row lock on`
}
