S='/legion/workspaces/cybermonklabs/legion/infra-10516.talks/packages/envoy/internal/dispatch/store/'
p=S+'row_security_message_closure_test.go'; s=open(p).read()
def rep(a,b):
    global s
    assert s.count(a)==1,(s.count(a),a); s=s.replace(a,b)
rep("""			`where message_id = '` + closureMessage + `' and login = 'erin'`, alpha, widened, []any{closureMessage}},""",
    """			`where message_id = '` + closureMessage + `' and login = 'erin'`, alpha, alpha, []any{closureMessage}},""")
rep('''return slices.Contains([]string{"delivery_intents", "events", "message_deliveries", "post_body_history", "request_keys"}, name)''',
    '''return slices.Contains([]string{"delivery_intents", "events", "message_deliveries", "post_body_history", "request_keys", "user_agent_thread_dismissed"}, name)''')
open(p,'w').write(s)
