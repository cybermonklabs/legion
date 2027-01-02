P = 'packages/envoy/internal/dispatch/'
def sub(*pairs):
    def edit(text):
        for old, new in pairs:
            assert text.count(old) == 1, (old, text.count(old))
            text = text.replace(old, new)
        return text
    return edit
EDIT = {P + 'api/platform/request_key_received.go': sub(
    ('Length: length}', 'Length: length + 1}'),
    ('if !core.RequestKeyPattern.MatchString(in.Key) {', 'if in.Key == "" {'))}
