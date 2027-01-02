import runpy
P = 'packages/envoy/internal/dispatch/'
def sub(*pairs):
    def edit(text):
        for old, new in pairs:
            assert text.count(old) == 1, (old, text.count(old))
            text = text.replace(old, new)
        return text
    return edit

def test(text):
    at = text.index('\n// TestTheListsReadBesideServingNameTheSchema')
    return sub(('\t"slices"\n', ''), ('\t"github.com/sjawhar/envoy/internal/dispatch/api"\n', ''), ('\t"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"\n', ''),
               ('\t"github.com/sjawhar/envoy/internal/dispatch/app"\n', ''))(text[:at])

EDIT = {
    P + 'app/schema_test.go': test,
    P + 'platform/routing/registry.go': sub(
        ('//   - Bytes have the format base64,', '//   - The required members stand in the order of the Go fields, as encoding/json writes them. Huma puts\n//     those of an embedded struct last.\n//   - Bytes have the format base64,'),
        ('\t\tfollowFields(schema, built, version)\n', '\t\tfollowFields(schema, built, version)\n\t\tinFieldOrder(schema.Required, built)\n'),
        ('func followFields(', '''func inFieldOrder(members []string, t reflect.Type) {
	order := map[string]int{}
	for index, field := range reflect.VisibleFields(t) {
		if name, _, _ := strings.Cut(field.Tag.Get("json"), ","); OnWire(field) {
			order[cmp.Or(name, field.Name)] = index
		}
	}
	slices.SortStableFunc(members, func(left, right string) int { return cmp.Compare(order[left], order[right]) })
}

func followFields(''')),
    P + 'platform/routing/registry_test.go': sub(
        ('type withEmbeddedPointer struct {', 'type withEmbeddedFirst struct {\n\tEmbeddedPart\n\tOwn string `json:"own"`\n}\n\ntype withEmbeddedPointer struct {'),
        ('\tEmbedded withEmbeddedPointer `json:"embedded"`\n', '\tEmbedded withEmbeddedPointer `json:"embedded"`\n\tFirst    withEmbeddedFirst   `json:"first"`\n'),
        ('\t\trequireJSON(t, "the members beside an embedded pointer",', '\t\trequireJSON(t, "the members after an embedded struct", component(t, registry, "WithEmbeddedFirst")["required"], `["inner", "own"]`)\n\t\trequireJSON(t, "the members beside an embedded pointer",')),
}
D = '        "//packages/envoy/internal/dispatch/'
def build(text):
    if '"schema.go"' in text and '"declared_operation_test.go"' in text and '<<<<' not in text: return text
    raise SystemExit('BUILD needs a hand:\n' + text)
EDIT[P + 'app/BUILD.bazel'] = build
