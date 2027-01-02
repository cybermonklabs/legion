P = 'packages/envoy/internal/dispatch/'
def sub(*pairs):
    def edit(text):
        for old, new in pairs:
            assert text.count(old) == 1, (old, text.count(old))
            text = text.replace(old, new)
        return text
    return edit
EDIT = {P + 'platform/routing/registry.go': sub(('\t\tinFieldOrder(schema.Required, built)\n', '\t\tinFieldOrder(nil, built)\n')),
        P + 'api/documents/schema.go': sub(
            ('\treader.Resolve()\n\treturn &schema.Answer', '\treader.Resolve()\n\tbody.Nodes, body.Marks = body.Marks, body.Nodes\n\treturn &schema.Answer'))}
