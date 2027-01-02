"""The handler of received runs a statement on a context of its own: TestAReadFromMemoryRunsNoStatement has to fail."""
def edit(text):
    old = '\tread, length, ok := s.Receiving.Received('
    assert text.count(old) == 1
    return text.replace(old, '\tif _, err := s.Store.Pool.Exec(s.Lifetime, "select 1 as read_by_the_handler"); err != nil {\n\t\treturn nil, err\n\t}\n' + old)
EDIT = {'packages/envoy/internal/dispatch/api/platform/request_key_received.go': edit}
