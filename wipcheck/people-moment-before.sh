#!/usr/bin/env bash
# people-moment-before.sh: how the reader of main at dde5e019093 (natslevel.ParseOffer, the only one that parses the name) reads the name of a copy of this change
d=$(mktemp -d) && mkdir "$d/natslevel" && echo H4sIAAAAAAAC/31WTW/jNhA9S79i4sOujVWcnIO6wKJAgcW22RTYnooioKWRREQmXZKK43b3v3dmSMmS483FUfjxZubxvSFvbuBBlU+qQTAq+A6fsaOvHXoILUJnG21ARj3YGhSUXe8DOqyg7begDP21XSWrtQOHpXWVv4NDqwKgKtv85iaheHTPukRaSVPK+AM6D/wZ8WHv7E579Gv4SpEZvbS7vTVoQjFJZoDh0DTK+GWL5ZPkt7WhhaCecEB971M1vFwHnzKEmoJBS3Ws8/15/XmuKa4LsMyzhQ+utOZ5ET+1afwiX+U5jXlZQOF/x6AqFdRnPIKOvHGS6B53aQaeaKo3FToiRpctZUf1UW5xHSXF8bwkKCms82yKuoEFmmd7vBYKrmXJQmLfEz9/9NgjR1bwj3wKw8YmXnvitABvwZruGCPDQYfW9ifuVVniXhKgyCfMTQT8jdfcwgdYXBuaW+R5Nh0fs1N9aCktCugeHNb6BWhuWgcj0IKgmmH+9YI7WmDreoQg9Ki/jRBPNY/1MtOx4sbZfp+UFYUZUmUdDrzO1OP7rS+d3hJZdp3XvSkj7DLu0iasIJ43/Jdnuk5omw3c8kDmMPTOTOnJs+/5heFYM/0mIa0/BatilFX+Xep5UM7jrKgY7NBaPxRIE/JRiJBr1dFMbd3k/GWcRpQ5ArmAVMXCT7WdQiwjXqxtBUvN7tpa261SoXF+Mz/6Scm3ZEbXo5Rr+t0WXUFxSdxwt0mwfv1LH+LxLVPWE7APxMcqz6TGAuwT75P87gVtGUFXI5lpYYzx7h3voN9I0c9wm0j8k072ngoeKOTioyB8IGq8cDMc7ug/Vuwj65W6zifSTrVjqRi7tdVxLR3hOlqUQ1BB7CXa7LCzqorwZatMI+2SNad9EK+R+9KiYV4ls78fLS4nM+R9SXiQGJgY6qKOIFLwVTVD9byD+mAz9GxNTXSwx5kRdGOomUettbpp0Q/W0fNMCf6tJE+mfitHOWhC8nOpp9RiosRQ4BV8hFO996ZD7wFfVBmok5HyuTwC2Unzk5smolHhsd+ny2lyGYi4pq7gZJYS76+/f+CKmQJJrWQBySjPWFSPhQSkcccnHXNnwwzuoIEGf2APmitO1JHo2YJXaQeDZERk0IYNx47L9pxz9aZvBILmv31LKQvOyb4pd4GblbaBAX10+AUPJsN94R79ynHxQOjmNgbLoK2JCrzwAihV10lnxq6eXerS/P1wt6e3h9zXnT2wOoMdhJrOcUxlOapaiC7SjmIU9llfT9UNu6hVA7fq6fVzLmYBXF3u6inKrK9LbqAcpieMVJDeLmd+u+jPyAbZYE4y8SYvnxPPXh2piSXy6EhOd4SKu4Y7f+of39Nj5EAPorvUK2dRqYuNRzC1jNS0FNDRMReYLgaY0UjJLhzw5JfBFL9qJK8KrCzOAr6EN+8WximmpzWIfyL7M/vU2nGWneLfxzPYZYwY76eMKhIBffl87jQB4SVcbCz59SIOkfJJNJAfryIef6Vd9EljdJHx/+dOPTfrnOOR3w1IrjGbV9a9vGmq0ZjxhY7MfIDfIzl1DR/TTEtSFO3wOFF3BxWWeqc6qHTD1ycLjS9Avlo4BqtdXqOqYt/9i85O1ZT4irHebMDoXDox8dzHYLVsW8nDhWevNmB0J6RKrj/Rc43+uXQf0VIJOX/aJLpfdT5h9Xv+P6WbzWQvDQAA | base64 -d | gunzip > "$d/natslevel/level.go" && cd "$d" || exit 1
cat > go.mod <<'M'
module before
go 1.24
M
cat > main_test.go <<'G'
package before
import ("testing"; "before/natslevel")
func TestAReleaseBeforeReadsTheNameAsOneWithoutTheWords(t *testing.T) {
	const words, build = " kinds=dispatch@2027-01-20T12:00:00Z,listener@until:2027-01-20T12:00:00Z,session native=no", " legion@0123456789abcdef0123456789abcdef01234567"
	for _, name := range []string{"envoy-broker-callout", natslevel.OfferName("envoy-broker-callout", 0, 1), natslevel.OfferName("envoy-broker-callout", 2, 2)} {
		for _, after := range []string{"", build} {
			for _, with := range []string{words, " kinds=none native=yes"} {
				a, b, c := natslevel.ParseOffer(name + after)
				d, e, f := natslevel.ParseOffer(name + with + after)
				t.Logf("%q: %d-%d %v", name+with+after, d, e, f)
				if a != d || b != e || c != f { t.Errorf("without the words it reads %d-%d %v", a, b, c) }
			}
		}
	}
}
G
GOWORK=off GOFLAGS=-mod=mod go test -count=1 -v . | cut -c1-300; exit "${PIPESTATUS[0]}"
