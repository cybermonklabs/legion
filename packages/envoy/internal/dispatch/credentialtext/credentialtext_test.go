package credentialtext

import (
	"strings"
	"testing"
)

const (
	commit = "3f2c9a1e7d0e4c559d5e0a4f5f0f7c113f2c9a1e"
	uuid   = "4b1f0c52-7d0e-4c55-9d5e-0a4f5f0f7c11"
)

func TestMaskReplacesWhatLooksLikeACredential(t *testing.T) {
	for _, test := range []struct{ name, text, want string }{
		{"a token of a known form", "Use gh" + "p_inventedtoken now", "Use [redacted] now"},
		{"a known form beside a dash", "é" + "gh" + "p_inventedtoken-s" + "k-inventedtoken", "égh" + "p_inventedtoken-[redacted]"},
		{"an agent token of Dispatch", "Use ds" + "p_inventedtoken now", "Use [redacted] now"},
		{"a signed web token", "It was ey" + "JpbnZlbnRlZA.ey" + "JpbnZlbnRlZA.c2ln, I think", "It was [redacted], I think"},
		{"a private key", "Key:\n-----BEGIN RSA PRIVATE" + " KEY-----\naW52\nZW50\n-----END RSA PRIVATE" + " KEY-----\nDone", "Key:\n[redacted]\nDone"},
		{"a private key with no end", "Key:\n-----BEGIN PRIVATE" + " KEY-----\naW52\nZW50", "Key:\n[redacted]"},
		{"a code#state pair", "Paste inventedcode-invented#inventedstate_invented here", "Paste [redacted] here"},
		{"secrets in a link", "https://example.com/back?Code=abc&next=1&state=x#access_token=y)", "https://example.com/back?Code=[redacted]&next=1&state=[redacted]#access_token=[redacted])"},
		{"a value after password:", "Password: invented1, then go on", "Password: [redacted], then go on"},
		{"a quoted value after is", "The API key is 'invented1'", "The API key is '[redacted]'"},
		{"a value after spaces that are not ASCII", "password\u00a0is\u2003invented1", "password\u00a0is\u2003[redacted]"},
		{"a digit that stands after the value's end", "secret=invented,1", "secret=[redacted],1"},
		{"the second name where the first has no value", "The password is wrong, token: invented1", "The password is wrong, token: [redacted]"},
		{"a name inside a value that has no digit", "secret:some-token is invented1", "secret:some-token is [redacted]"},
		{"a name inside a replaced value", "secret:invented1token: invented2", "secret:[redacted] invented2"},
		{"a long string of mixed letters and digits", "It is aB3dE5fG7hI9jK1lM3nO5", "It is [redacted]"},
		{"a string of 40 with one digit", "It is " + strings.Repeat("Invented", 5) + "1", "It is [redacted]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := Mask(test.text).String(); got != test.want {
				t.Errorf("Mask(%q) = %q, want %q", test.text, got, test.want)
			}
		})
	}
}

func TestMaskKeepsWhatIsNoCredential(t *testing.T) {
	for _, text := range []string{
		"",
		"Merge " + commit + " and close " + uuid + ".",
		"Merge " + strings.ToUpper(commit) + ".",
		"Merge 3F2c9A1e7D0e4C559d5E0a4F5f0F7c113f2C9a1E.",
		"The password is correct horse battery staple",
		"password: short1",
		"The passwords: invented1 and mypassword: invented1 and épassword: invented1",
		"TestAReaderSeesTheNewestAnswer in a-long-branch-name-of-2026",
		"The code is 123456 or AB12-CD34",
		"tokens: 30000000 of input",
		"dsp_token and mydsp_inventedtoken",
		"https://example.com/back?decode=abc",
	} {
		if got := Mask(text).String(); got != text {
			t.Errorf("Mask(%q) = %q, want it unchanged", text, got)
		}
	}
}

func TestMaskReadsManyNamesInOneWordOnce(t *testing.T) {
	names := strings.Repeat("token:", 1<<16)
	if Mask(names).String() != names || Mask("1"+names).String() != "1"+names {
		t.Error("Mask changed a word of names without a value")
	}
}

func TestMaskWithCodesReplacesShortCodesToo(t *testing.T) {
	for _, test := range []struct{ text, want string }{
		{"123456", "[redacted]"},
		{"It is 12345678.", "It is [redacted]."},
		{"The code is 482913. Use it now", "The code is [redacted]. Use it now"},
		{"_The code is 482913._ (482913.) 482913...", "_The code is [redacted]._ ([redacted].) [redacted]..."},
		{"123456.7, 123456.txt and 123456.é", "123456.7, 123456.txt and 123456.é"},
		{"It is 1234567, go", "It is [redacted], go"},
		{"Enter AB12-CD34 there", "Enter [redacted] there"},
		{"Enter AB12-CD34-EF56", "Enter [redacted]-EF56"},
		{"12345 and 123456789", "12345 and 123456789"},
		{"PR #123456, /123456, 1.123456, 2026-123456, x123456 and é123456", "PR #123456, /123456, 1.123456, 2026-123456, x123456 and é123456"},
		{"123456/a, 123456-a, 123456é", "123456/a, 123456-a, 123456é"},
		{"AB12-CD345, éAB12-CD34 and AB12-CD34é", "AB12-CD345, éAB12-CD34 and AB12-CD34é"},
		{"password: invented1 and 123456", "password: [redacted] and [redacted]"},
		{commit + " " + uuid, commit + " " + uuid},
	} {
		if got := MaskWithCodes(test.text).String(); got != test.want {
			t.Errorf("MaskWithCodes(%q) = %q, want %q", test.text, got, test.want)
		}
	}
}

func TestAboutLoginCodeReadsWhatAQuestionAsksFor(t *testing.T) {
	for _, test := range []struct {
		question string
		want     bool
	}{
		{"Please sign in and send me the code", true},
		{"Which one-time\ncode did you get?", true},
		{"What is the CODE? Paste it as your answer", true},
		{"2FA code", true},
		{"login " + strings.Repeat("é", 78) + " code", true},
		{"login " + strings.Repeat("é", 79) + " code", false},
		{"May I merge the code?", false},
		{"May I change the login page?", false},
		{"Does the codebase login decode?", false},
		{"logincode", false},
		{"élogin code", false},
		{"login codeé", false},
		{"", false},
	} {
		if got := AboutLoginCode(test.question); got != test.want {
			t.Errorf("AboutLoginCode(%q) = %t, want %t", test.question, got, test.want)
		}
	}
}

func TestMaskedTextsAreJoinedUnderTheirLabels(t *testing.T) {
	chosen, written := Mask("Ship it"), Mask("password: invented1")
	for _, test := range []struct {
		name            string
		chosen, written Masked
		want            string
	}{
		{"both", chosen, written, "Chose: Ship it | Wrote: password: [redacted]"},
		{"a choice alone", chosen, Mask(""), "Chose: Ship it"},
		{"words alone", Mask(""), written, "Wrote: password: [redacted]"},
		{"neither", Mask(""), Mask(""), ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := Join(" | ", test.chosen.Labelled("Chose: "), test.written.Labelled("Wrote: ")).String()
			if got != test.want {
				t.Errorf("the joined text is %q, want %q", got, test.want)
			}
		})
	}
}
