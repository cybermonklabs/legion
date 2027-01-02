"""python3 -I edit_c.py <tree>: the points of the review of #23319, on the files of its head"""
import sys

N = sys.argv[1] + "/packages/envoy/internal/cipher/natscallout/"


def change(name, *pairs):
    text = open(N + name, encoding="utf-8").read()
    for old, new in pairs:
        if text.count(old) != 1:
            sys.exit(f"{name}: {text.count(old)} times: {old[:90]!r}")
        text = text.replace(old, new)
    open(N + name, "w", encoding="utf-8").write(text)


change(
    "decide.go",
    (
        "	// that began together do not all end together. The operator keeps its own limit, and topology's tool does\n"
        "	// not reconnect. Neither gets a drawn length. Expires is the end before the draw.\n",
        "	// that began together do not all end together. The operator keeps its own limit, and topology's tool does\n"
        "	// not reconnect. Neither gets a drawn length, nor does ClickHouse. Expires is the end before the draw.\n",
    ),
)
change(
    "login_end_test.go",
    (
        '		"mail":               {account: roleServiceAccount, issued: now, expiry: now.Add(time.Hour)},\n	}\n',
        '		"mail":               {account: roleServiceAccount, issued: now, expiry: now.Add(time.Hour)},\n	}\n'
        "	issuer, issuerPublic := newIssuer(t)\n"
        "	clickHouse, _ := clickHouseJWT(t, issuer, now, now.Add(time.Hour))\n",
    ),
    (
        "	startServiceWith(t, settings, Deps{Introspect: introspector(slices.Collect(maps.Values(sessions))...), ServiceToken: serviceTokens(tokens),\n"
        "		Now: clock, LoginDraw: draw}, Decide)\n"
        "	for _, row := range []struct {\n		token string\n		spans []int64\n	}{\n",
        "	startServiceWith(t, settings, Deps{Introspect: introspector(slices.Collect(maps.Values(sessions))...), ServiceToken: serviceTokens(tokens),\n"
        "		ClickHouseIssuer: issuerPublic, Now: clock, LoginDraw: draw}, Decide)\n"
        "	service := func(t *testing.T, token string) *nats.Conn {\n"
        "		return connectWithPassword(t, url, natscred.ServiceUser, token)\n	}\n"
        "	sessionOf := func(t *testing.T, name string) *nats.Conn { return connectSessionAt(t, url, sessions[name], clock) }\n"
        "	for _, row := range []struct {\n		login   string\n		connect func(t *testing.T, login string) *nats.Conn\n		spans   []int64\n	}{\n",
    ),
    *(
        (f'		{{"{name}", []int64', f'		{{"{name}", {how}, []int64')
        for name, how in (
            ("long", "service"),
            ("short", "service"),
            ("two-minutes", "service"),
            ("almost-two-minutes", "service"),
            ("operator", "service"),
            ("topology", "service"),
            ("session-of-540-seconds", "sessionOf"),
            ("session-of-900-seconds", "sessionOf"),
            ("session-of-119-seconds", "sessionOf"),
        )
    ),
    (
        '		{"mail", []int64{420, 465, 510, 555, 600}},\n',
        '		{"clickhouse", func(t *testing.T, _ string) *nats.Conn {\n'
        "			return connectWithPassword(t, url, natscred.ClickHouseUser, clickHouse)\n"
        "		}, []int64{900, 900, 900, 900, 900}},\n"
        '		{"mail", func(t *testing.T, token string) *nats.Conn {\n'
        "			return connectWithPassword(t, url, natscred.RoleServiceUser, token)\n"
        "		}, []int64{420, 465, 510, 555, 600}},\n",
    ),
    (
        "		t.Run(row.token, func(t *testing.T) {\n",
        "		t.Run(row.login, func(t *testing.T) {\n",
    ),
    (
        "			connect := func() *nats.Conn { return connectWithPassword(t, url, natscred.ServiceUser, row.token) }\n"
        '			if row.token == "mail" {\n'
        "				connect = func() *nats.Conn { return connectWithPassword(t, url, natscred.RoleServiceUser, row.token) }\n"
        "			} else if s, ok := sessions[row.token]; ok {\n"
        "				connect = func() *nats.Conn { return connectSessionAt(t, url, s, clock) }\n"
        "			}\n",
        "",
    ),
    (
        "				request, user := wire.login(t, connect())\n",
        "				request, user := wire.login(t, row.connect(t, row.login))\n",
    ),
)
