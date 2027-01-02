import re
D = "packages/envoy/internal/dispatch/api/"
S = "packages/contracts/schemas/dispatch-openapi-v2/paths/"


def misc(t, m):
    past = ('\t"At a past time the search finds comments and documents by their words alone, without own-window meaning scores or block_id. "+\n'
            '\t"A past-time search of those kinds alone takes no meaning slot, makes no embedding call and answers with no degraded marker. "+\n'
            '\t"Issues and asks at a past time still match by words and meaning. degraded names why a search that wanted meaning answered "+\n')
    t, n = re.subn(r"<<<<<<< .*?\n.*?>>>>>>> [0-9a-f]+\n", lambda _: past, t, flags=re.S)
    assert n == 1, n
    return t


def rows(t, m):
    old = 'Reads: asOfOne(func(*AsOfWorld) string { return "/api/v2/me/inbox" }), Window: apitest.MeInboxWindow},\n'
    assert m.count(old) == 1
    return m.replace(old, old +
        '\t{Route: "GET /api/v2/events", Reads: func(*AsOfWorld) []apitest.AsOfRead {\n'
        "\t\treturn []apitest.AsOfRead{\n"
        '\t\t\t{Target: "/api/v2/events"}, {Target: "/api/v2/events?after=3&limit=5&offset=2"}, {Target: "/api/v2/events?sort=-id&limit=5"},\n'
        "\t\t}\n\t}},\n"
        '\t{Route: "GET /api/v2/search-results", Reads: asOfSearchReads("/api/v2/search-results")},\n')


SOLVE = {D + "search/v2_misc.go": misc, D + "apitest/testserver/module_api.go": rows,
         D + "apitest/testserver/module_platform.go": lambda t, m: None, D + "apitest/testserver/module_search.go": lambda t, m: None}
for f in ("%2Fapi%2Fv2%2Fevents.json", "%2Fapi%2Fv2%2Fissues%2F%7Bkey%7D%2Fevents.json", "%2Fapi%2Fv2%2Fsearch-results.json"):
    SOLVE[S + f] = lambda t, m: m
