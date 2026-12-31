package slackpost_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/slackpost"
	"github.com/sjawhar/envoy/slackpost/slackposttest"
)

func TestPostFindsTheLinksSlackPostTSFinds(t *testing.T) {
	for _, row := range []struct {
		text  string
		extra map[string]string
		link  string
	}{
		{"foo.bar_baz.svc", nil, ""},
		{"See a.b.svc_x and c.svc.", nil, "c.svc."},
		{"x.svc:99999 here", nil, "x.svc:99999"},
		{"x.svc:123456 here", nil, "x.svc"},
		{"(dispatch.svc)", nil, "dispatch.svc"},
		{"mail user@dispatch.svc now", nil, ""},
		{"path /dispatch.svc now", nil, ""},
		{"50%dispatch.svc", nil, ""},
		{"dispatch.svc-x", nil, ""},
		{"dispatch.svc..x", nil, "dispatch.svc."},
		{"dispatch.svc_ ok", nil, ""},
		{"a.b.c.d.e.f.svc", nil, "a.b.c.d.e.f.svc"},
		{"10.0.0.1", nil, "10.0.0.1"},
		{"10.0.0.1.5", nil, ""},
		{"[::1]", nil, "[::1]"},
		{"[::1]:80/x", nil, "[::1]:80"},
		{"x[::1]", nil, ""},
		{"see [::ffff:8.8.8.8]", nil, ""},
		{"https://example.com/?next=http://dispatch.svc", nil, ""},
		{"ftp://dispatch.svc/x", nil, ""},
		{"HTTPS://Dispatch.SVC", nil, "HTTPS://Dispatch.SVC"},
		{"http://dispatch.svc%2e/x", nil, "http://dispatch.svc%2e/x"},
		{"http://ДИСПАТЧ.svc/", nil, "http://ДИСПАТЧ.svc/"},
		{"http://a．svc/", nil, "http://a．svc/"},
		{"http://xn--abc.svc/", nil, ""},
		{"http://[fe80::1%25eth0]/", nil, ""},
		{"see 169.254.169.254:80", nil, "169.254.169.254:80"},
		{"http://0.0.0.0:80", nil, "http://0.0.0.0:80"},
		{"http://100.64.0.1", nil, "http://100.64.0.1"},
		{"http://100.128.0.1", nil, ""},
		{"http://4294967295/", nil, ""},
		{"http://dispatch", nil, "http://dispatch"},
		{"http://localhost:3000/x", nil, "http://localhost:3000/x"},
		{"http://foo.bar:abc/", nil, ""},
		{"abcdefghijklmnopqrstuvwxyzabcdefg://dispatch.svc", nil, ""},
		{"abcdefghijklmnopqrstuvwxyzabcdef://dispatch.svc", nil, ""},
		{"&lt;http://dispatch.svc&gt;", nil, "http://dispatch.svc"},
		{"x://dispatch.svc", nil, ""},
		{"See dispatch.svc-1:80", nil, ""},
		{"see http:///dispatch.svc/", nil, "http:///dispatch.svc/"},
		{"see http:\\\\dispatch.svc", nil, "dispatch.svc"},
		{"See http://u@/x and 10.1.1.1", nil, "10.1.1.1"},
		{"See dispatch:8766.", map[string]string{"DISPATCH_URL": "http://dispatch:8766", "DISPATCH_PUBLIC_URL": "https://dispatch.example.org"}, "dispatch:8766"},
		{"See Dispatch:8766", map[string]string{"DISPATCH_URL": "http://dispatch:8766", "DISPATCH_PUBLIC_URL": "https://dispatch.example.org"}, "Dispatch:8766"},
		{"See dispatch.:8766", map[string]string{"DISPATCH_URL": "http://dispatch:8766", "DISPATCH_PUBLIC_URL": "https://dispatch.example.org"}, "dispatch.:8766"},
		{"http://dispatch.:1", map[string]string{"DISPATCH_URL": "http://dispatch:8766", "DISPATCH_PUBLIC_URL": "https://dispatch.example.org"}, "http://dispatch.:1"},
		{"see http://1.2.3:80 and", nil, ""},
		{"see http://127.1).", nil, "http://127.1"},
		{"café.svc", nil, ""},
		{"é10.0.0.1", nil, "10.0.0.1"},
		{"😀dispatch.svc", nil, "dispatch.svc"},
		{"x10.0.0.1", nil, ""},
		{"_10.0.0.1", nil, ""},
		{"-10.0.0.1", nil, ""},
		{"see http://[::]:80", nil, "http://[::]:80"},
		{"see [1.2.3.4]", nil, ""},
		{"see [10.0.0.1]:9", nil, "[10.0.0.1]:9"},
		{"see [::a60:c22]", nil, "[::a60:c22]"},
		{"see 0x7f000001", nil, ""},
		{"http://example.com\thttp://dispatch.svc", nil, "http://dispatch.svc"},
		{"see 192.168.1.1/24", nil, "192.168.1.1"},
		{"see 172.32.0.1 and 172.31.255.255", nil, "172.31.255.255"},
		{"http://*.svc/", nil, "http://*.svc/"},
		{"http://a_b.svc.", nil, "http://a_b.svc."},
		{"see http://example.org:8080/docs.svc and", nil, ""},
		{"DISPATCH.SVC", nil, "DISPATCH.SVC"},
		{"http://dispatch.example.org/x", map[string]string{"DISPATCH_URL": "https://Dispatch.Example.org.", "DISPATCH_PUBLIC_URL": "https://pub.example.org"}, "http://dispatch.example.org/x"},
		{"http://foo:1", map[string]string{"DISPATCH_URL": "foo://bar", "DISPATCH_PUBLIC_URL": "https://x"}, "http://foo:1"},
		{"see bar:1", map[string]string{"DISPATCH_URL": "foo://Bar:9/", "DISPATCH_PUBLIC_URL": "https://x"}, "bar:1"},
		{"see host:1", map[string]string{"DISPATCH_URL": "file://host/x", "DISPATCH_PUBLIC_URL": "https://x"}, "host:1"},
	} {
		t.Run(row.text, func(t *testing.T) {
			var env []string
			for name, value := range row.extra {
				env = append(env, name+"="+value)
			}

			said, refused := outcome(t, env, slackpost.Request{Channel: reply.Channel, Thread: reply.Thread, Text: row.text}, 0)

			if row.link == "" {
				wantClass(t, refused, slackpost.SecretNameUnset, slackpost.NotPosted)
				return
			}
			wantClass(t, refused, slackpost.LinkInsideCluster, slackpost.NotPosted)
			if want := "the reply links " + row.link + ", an address inside the cluster nobody in Slack can open; link Dispatch's dashboard instead (dispatch prints it when DISPATCH_PUBLIC_URL is set); nothing was posted"; said != want {
				t.Errorf("said %q, want %q", said, want)
			}
		})
	}
}

func TestPostValidatesSlackAPIBaseURLs(t *testing.T) {
	for _, row := range []struct {
		override string
		allowed  bool
	}{
		{"https://x", true},
		{"http://LOCALHOST:80/", true},
		{"http://[::1]/", true},
		{"http://[0:0::1]/", true},
		{"http://127.0.0.1.:1/", true},
		{"http://127.000.000.001/", true},
		{"http://2130706433/", true},
		{"http://0177.0.0.1/", true},
		{"http://localhost./", false},
		{"https://", false},
		{"https:x", true},
		{"http://:80", false},
		{"HTTPS:\\\\x", true},
		{" https://x ", true},
		{"https://x:65535", true},
		{"https://x:65536", false},
		{"https://x:0", true},
		{"https://%41/", true},
		{"https://a%2fb/", false},
		{"http://[::ffff:127.0.0.1]/", false},
		{"javascript:alert(1)", false},
		{"https://u:p@x/", false},
		{"https://x/api?tenant=example", false},
		{"https://x/api#", false},
		{"https://x\ty/", true},
		{"https://x y/", false},
		{"https://[::1/", false},
		{"https://[::1]x/", false},
	} {
		t.Run(row.override, func(t *testing.T) {
			env := []string{"PATH=" + t.TempDir(), "SLACK_POST_SECRET_NAME=" + slackposttest.SecretName, "SLACK_POST_API_URL=" + row.override}

			_, refused := outcome(t, env, reply, 0)

			if row.allowed {
				wantClass(t, refused, slackpost.BrokerClientMissing, slackpost.NotPosted)
			} else {
				wantClass(t, refused, slackpost.APIURLInvalid, slackpost.NotPosted)
			}
		})
	}
}

func TestServeRejectsMalformedRequestsWithoutContactingSlack(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	for _, row := range []struct {
		name  string
		stdin string
	}{
		{"non-string channel", `{"api":"` + slack.URL + `","channel":5,"text":"hello"}`},
		{"null text", `{"api":"` + slack.URL + `","channel":"C00000000","text":null}`},
		{"missing text", `{"api":"` + slack.URL + `","channel":"C00000000"}`},
		{"array thread", `{"api":"` + slack.URL + `","channel":"C00000000","thread_ts":["1.2"],"text":"hello"}`},
		{"query in API base", input(slack.URL+"?tenant=example", nil, "hello")},
		{"fragment in API base", input(slack.URL+"#fragment", nil, "hello")},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := serve(t, granted(), row.stdin); got != "{\"unsent\":\"the poster could not read the reply to post\"}\n" {
				t.Errorf("line %q, want an unsent request", got)
			}
		})
	}
	if reads, posts := slack.Reads(), slack.Calls(); len(reads) != 0 || len(posts) != 0 {
		t.Errorf("malformed input made %d reads and %d posts", len(reads), len(posts))
	}
}

func TestServeCanonicalizesSlackAPIBase(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	api := strings.Replace(slack.URL, "127.0.0.1", "2130706433", 1)
	if api == slack.URL {
		t.Fatalf("fake Slack URL %q does not use the IPv4 loopback address", slack.URL)
	}
	api = strings.TrimSuffix(api, "/api") + "/old/%2E%2e/api/"
	if got := serve(t, granted(), input(api, nil, "hello")); got != "{\"ts\":\"1700000000.000200\",\"channel\":\"C00000000\"}\n" {
		t.Errorf("line %q, want a posted message", got)
	}
	if reads, posts := slack.Reads(), slack.Calls(); len(reads) != 1 || len(posts) != 1 {
		t.Errorf("loopback got %d reads and %d posts, want one each", len(reads), len(posts))
	}
}
