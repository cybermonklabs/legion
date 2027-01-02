"""TestAReadFromMemoryRunsNoStatement, for an operation too: the route table holds no handler of one."""
F = 'packages/envoy/internal/dispatch/api/tests/routes/from_memory_test.go'
def once(text, old, new):
    assert text.count(old) == 1, (text.count(old), old)
    return text.replace(old, new)
def edit(t):
    t = once(t, '''// first asks. The layers in front of the handler make theirs before it, and those don't count. A read whose handler no request
// reaches has to be one that its drive expects to be refused with 403.
''', '''// first asks. The layers in front of the handler make theirs before it, and those don't count. A read whose handler no request
// reaches has to be one that its drive expects to be refused with 403. The table holds no handler of an operation, so the
// server itself answers that read, and ownStatements takes off what the layers run.
''')
    t = once(t, '''		reached := false
		chain := testserver.ChainOf(t, served, table, route, func(w http.ResponseWriter, r *http.Request) {
			reached = true
			from := world.Tracer.Count()
			route.Handler(w, r)
			for _, statement := range world.Tracer.Since(from) {
				if statement.Sql != access.VisibleProjectsSQL {
					t.Errorf("%s answers from memory (%s), but its handler ran %.200s", name, drive.FromMemory, strings.Join(strings.Fields(statement.Sql), " "))
				}
			}
		})
		target := world.Fill(t, testserver.DriveAt(t, table, route, drive).Target)
		for _, sender := range senders {
			world.Tracer.Window(t, name+" as "+sender.Who, func() {
				chain.ServeHTTP(httptest.NewRecorder(), sender.Request(t, target))
			})
		}
''', '''		reached, operation := false, route.Ref.NamesOperation()
		requireNone := func(statements []apitest.DrivenStatement) {
			for _, statement := range statements {
				if statement.Sql != access.VisibleProjectsSQL {
					t.Errorf("%s answers from memory (%s), but its handler ran %.200s", name, drive.FromMemory, strings.Join(strings.Fields(statement.Sql), " "))
				}
			}
		}
		chain := testserver.ChainOf(t, served, table, route, func(w http.ResponseWriter, r *http.Request) {
			reached = true
			if operation {
				return
			}
			from := world.Tracer.Count()
			route.Handler(w, r)
			requireNone(world.Tracer.Since(from))
		})
		target := world.Fill(t, testserver.DriveAt(t, table, route, drive).Target)
		for _, sender := range senders {
			send := func(to http.Handler) (statements []apitest.DrivenStatement, status int) {
				response := httptest.NewRecorder()
				statements = world.Tracer.Window(t, name+" as "+sender.Who, func() { to.ServeHTTP(response, sender.Request(t, target)) })
				return statements, response.Code
			}
			layers, _ := send(chain)
			if !operation {
				continue
			}
			first, status := send(api.ServerMountedForTest(served))
			second, _ := send(api.ServerMountedForTest(served))
			if want := max(drive.Status, http.StatusOK); status != want {
				t.Errorf("%s as %s answered %d, want %d", name, sender.Who, status, want)
			}
			requireNone(ownStatements(layers, first, second))
		}
''')
    return t + '''
// ownStatements is what the handler of an operation runs: each statement that the server runs for both of two requests and more
// often than the layers alone run it for one. A layer reads its caller again once the last read of them is too old
// (identity.IdentityCacheTTL), which is for one of the two requests at most.
func ownStatements(layers, first, second []apitest.DrivenStatement) []apitest.DrivenStatement {
	times := func(sql string, in []apitest.DrivenStatement) (ran int) {
		for _, statement := range in {
			if statement.Sql == sql {
				ran++
			}
		}
		return ran
	}
	return slices.DeleteFunc(slices.Clone(first), func(statement apitest.DrivenStatement) bool {
		return min(times(statement.Sql, first), times(statement.Sql, second)) <= times(statement.Sql, layers)
	})
}
'''
def whole(t):
    return once(edit(t), '\t"net/http/httptest"\n\t"strings"\n', '\t"net/http/httptest"\n\t"slices"\n\t"strings"\n')
EDIT = {F: whole}
