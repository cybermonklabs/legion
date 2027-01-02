package main

import (
	"fmt"
	"strings"
)

const (
	measureLoadNotServed         = "load.addresses_not_served"
	measureLoadNotServedInWarmup = "load.addresses_not_served_in_warmup"
	notServedNamedInLine         = 10
)

func (in judgeInput) notServedMeasures() []measure {
	rows := in.Load.NotServed
	if rows == nil {
		m := atMostMeasure(measureLoadNotServed, 0, 0, unitCount)
		m.Value, m.State, m.Gated = nil, measureUnmeasured, false
		m.Reason = "the run's record does not count the requests to addresses that the server does not serve"
		return []measure{m}
	}
	of := func(count func(addressNotServed) (sent, notServed int64)) (total int64, text string) {
		var named []string
		more := 0
		for _, row := range rows {
			sent, n := count(row)
			if n == 0 {
				continue
			}
			total += n
			if len(named) == notServedNamedInLine {
				more++
				continue
			}
			named = append(named, fmt.Sprintf("%s: %d of %d sent (%s)", row.Address, n, sent, row.Reason))
		}
		text = strings.Join(named, "; ")
		if more > 0 {
			text += fmt.Sprintf("; and %d more in the report's table of them", more)
		}
		return total, text
	}
	total, named := of(func(r addressNotServed) (int64, int64) { return r.Sent, r.NotServed })
	window := atMostMeasure(measureLoadNotServed, float64(total), 0, unitCount)
	window.Reason = named
	out := []measure{window}
	if total, named := of(func(r addressNotServed) (int64, int64) { return r.WarmupSent, r.WarmupNotServed }); total > 0 {
		warmup := diagnostic(measureLoadNotServedInWarmup, float64(total), unitCount)
		warmup.Reason = "warning: " + named
		out = append(out, warmup)
	}
	return out
}

func (in judgeInput) notServed() []addressNotServed {
	if in.Load == nil {
		return nil
	}
	return in.Load.NotServed
}

func renderNotServedMarkdown(b *strings.Builder, rows []addressNotServed) {
	if len(rows) == 0 {
		return
	}
	share := func(n, sent int64) string {
		if sent == 0 {
			return "-"
		}
		return fmt.Sprintf("%.1f%%", 100*float64(n)/float64(sent))
	}
	fmt.Fprintf(b, "\n## Addresses of the load that the server does not serve\n\nAn address is a route with the names of the query fields sent to it. The server answered these requests with a 404 for an unknown route (`%s`), a 410 for a route that ended (`%s`) or `%s`. One of them in the measured window fails the run.\n\n",
		notServedNoRoute, notServedEnded, notServedQueryKey)
	fmt.Fprint(b, "| address | why | sent | not served | share | sent in the warm-up | not served in the warm-up | share |\n| --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, r := range rows {
		fmt.Fprintf(b, "| %s | %s | %d | %d | %s | %d | %d | %s |\n", mdCell(r.Address), mdCell(r.Reason), r.Sent, r.NotServed, share(r.NotServed, r.Sent),
			r.WarmupSent, r.WarmupNotServed, share(r.WarmupNotServed, r.WarmupSent))
	}
}
