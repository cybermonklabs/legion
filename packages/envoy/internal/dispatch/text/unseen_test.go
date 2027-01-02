package text

import "testing"

func TestUnseen(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		letters string
		want    bool
	}{
		{" \t\n\u00a0\u2003\u3000", true},
		{"\u200b\u200d\u2060\ufeff\u00ad\u034f\u3164\ufe0f\U000e0061", true},
		{"\x01\u0085\u2800", true},
		{"a.\u00b7\u2801\u0600\ufff9\U0001F600", false},
	} {
		for _, letter := range test.letters {
			if got := Unseen(letter); got != test.want {
				t.Errorf("Unseen(%U) = %v, want %v", letter, got, test.want)
			}
		}
	}
}
