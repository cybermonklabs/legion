package topology_test

import (
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/topology"
)

var fill = big.NewRat(1, 2)

const floorBytes = 64 * mib

func limitOver(bytes *big.Rat) int64 {
	return roundUpToMiB(new(big.Rat).Quo(bytes, fill))
}

func roundUpToMiB(bytes *big.Rat) int64 {
	mibs := new(big.Rat).Quo(bytes, big.NewRat(mib, 1))
	whole := new(big.Int).Quo(mibs.Num(), mibs.Denom())
	if new(big.Int).Mul(whole, mibs.Denom()).Cmp(mibs.Num()) != 0 {
		whole.Add(whole, big.NewInt(1))
	}
	return whole.Int64() * mib
}

func tenfold(bytes *big.Rat) int64 { return limitOver(new(big.Rat).Mul(bytes, big.NewRat(10, 1))) }

func atThirtyPercentFree(bytes *big.Rat) int64 {
	return roundUpToMiB(new(big.Rat).Quo(bytes, big.NewRat(7, 10)))
}

const owedBy = "states no value: owed by "

func valueOf(n topology.Number) (*big.Rat, string) {
	if n.Value == "" {
		if n.Owed == "" {
			return nil, "states no value and names no one who owes it"
		}
		return nil, owedBy + n.Owed
	}
	value, ok := new(big.Rat).SetString(n.Value)
	if !ok || value.Sign() < 0 {
		return nil, "states " + strconv.Quote(n.Value) + ", which is no number of zero or more"
	}
	return value, ""
}

func atTenTimes(rate *big.Rat, basis topology.Basis) (*big.Rat, bool) {
	switch basis {
	case topology.Today:
		return new(big.Rat).Mul(rate, big.NewRat(10, 1)), true
	case topology.TenTimes:
		return rate, true
	}
	return nil, false
}

func sizingBytes(sizing *topology.Sizing) (*big.Rat, []string) {
	if len(sizing.Terms) == 0 {
		return nil, []string{"the input has no term"}
	}
	var missing []string
	sum := new(big.Rat)
	for _, term := range sizing.Terms {
		what := term.What
		size, why := valueOf(term.Size)
		if why != "" {
			missing = append(missing, "the size of "+what+" "+why)
		}
		var count *big.Rat
		switch {
		case term.Rate != nil && term.Hold != nil && term.Count == nil:
			rate, whyRate := valueOf(term.Rate.Number)
			hold, whyHold := valueOf(*term.Hold)
			if whyRate != "" {
				missing = append(missing, "the rate of "+what+" "+whyRate)
			}
			if whyHold != "" {
				missing = append(missing, "the hold time of "+what+" "+whyHold)
			}
			if rate != nil {
				ten, ok := atTenTimes(rate, term.Rate.Basis)
				if !ok {
					missing = append(missing, "the rate of "+what+" names no basis, today or ten times")
				} else if hold != nil {
					count = new(big.Rat).Mul(ten, hold)
				}
			}
		case term.Rate == nil && term.Hold == nil && term.Count != nil:
			count, why = valueOf(*term.Count)
			if why != "" {
				missing = append(missing, "the count of "+what+" "+why)
			}
		default:
			missing = append(missing, what+" states neither a rate with a hold time nor a count")
		}
		if term.History != nil {
			history, whyHistory := valueOf(*term.History)
			if whyHistory != "" {
				missing = append(missing, "the history depth of "+what+" "+whyHistory)
			} else if count != nil {
				count = new(big.Rat).Mul(count, history)
			}
		}
		if size != nil && count != nil {
			sum.Add(sum, new(big.Rat).Mul(size, count))
		}
	}
	if len(missing) > 0 {
		return nil, missing
	}
	return sum, nil
}

func owedOnly(missing []string) bool {
	for _, why := range missing {
		if !strings.Contains(why, owedBy) {
			return false
		}
	}
	return len(missing) > 0
}

func setMaxBytes(store *topology.Store, limit int64) {
	switch {
	case store.Bucket != nil:
		bucket := *store.Bucket
		bucket.MaxBytes = limit
		store.Bucket = &bucket
	case store.Object != nil:
		object := *store.Object
		object.MaxBytes = limit
		store.Object = &object
	default:
		stream := *store.Stream
		stream.MaxBytes = limit
		store.Stream = &stream
	}
}

func rowIndex(t *testing.T, stores []topology.Store, name string) int {
	t.Helper()
	i := slices.IndexFunc(stores, func(store topology.Store) bool { return store.Name() == name })
	if i < 0 {
		t.Fatalf("the table holds no row %s", name)
	}
	return i
}

func added(got, base []string) []string {
	var extra []string
	for _, fault := range got {
		if !slices.Contains(base, fault) {
			extra = append(extra, fault)
		}
	}
	return extra
}

var keyedBuckets = []string{
	topology.ListenerStateBucket, topology.LastSeenBucket, topology.SessionConsumersBucket, topology.PrivateProjectsBucket, "legion_tasks",
	topology.FanoutStateBucket, topology.FanoutLivenessBucket,
}

func keyed(store topology.Store) bool {
	return store.Bucket != nil && slices.Contains(keyedBuckets, store.Bucket.Bucket)
}

func sizingFaults(store topology.Store) []string {
	name, sizing := store.Name(), store.Sizing
	if sizing == nil {
		return []string{fmt.Sprintf("%s (%s): states no input, the size of one message, its rate and how long the store holds it, each with its source", name, store.Owner)}
	}
	var faults []string
	add := func(format string, args ...any) { faults = append(faults, name+": "+fmt.Sprintf(format, args...)) }
	named := func(label string, n topology.Number) {
		if _, why := valueOf(n); why != "" {
			if !strings.HasPrefix(why, owedBy) {
				add("%s %s", label, why)
			}
			return
		}
		if n.Source == "" {
			add("%s names no source", label)
		}
		if (n.Query == "") != n.EvaluatedAt.IsZero() {
			add("%s names a query without its evaluation time, or a time without its query", label)
		}
	}
	if sizing.Source == "" {
		add("the input names no source of its rule")
	}
	if len(sizing.Terms) == 0 {
		add("the input has no term")
	}
	for _, term := range sizing.Terms {
		what := term.What
		if what == "" {
			add("a term names nothing it counts")
			what = "a term"
		}
		named("the size of "+what, term.Size)
		switch {
		case term.Rate != nil && term.Hold != nil && term.Count == nil:
			named("the rate of "+what, term.Rate.Number)
			if term.Rate.Basis != topology.Today && term.Rate.Basis != topology.TenTimes {
				add("the rate of %s names no basis, today or ten times", what)
			}
			named("the hold time of "+what, *term.Hold)
		case term.Rate == nil && term.Hold == nil && term.Count != nil:
			named("the count of "+what, *term.Count)
		default:
			add("%s states neither a rate with a hold time nor a count", what)
		}
		switch {
		case term.History != nil:
			named("the history depth of "+what, *term.History)
			if keyed(store) && term.History.Value != "" {
				if want := strconv.Itoa(int(max(store.Bucket.History, 1))); term.History.Value != want {
					add("the history depth of %s is %q, the bucket's History %s", what, term.History.Value, want)
				}
			}
		case keyed(store):
			add("%s states no history depth, the records the bucket keeps of each key", what)
		}
	}
	if store.Subjects != nil {
		named("the subject count", *store.Subjects)
	}
	return faults
}

func heldFor7Days(readings map[string]map[string]string) map[string]bool {
	held := map[string]bool{}
	for name := range readings["windowStartBytes"] {
		held[name] = true
	}
	return held
}

func newStoreFaults(stores []topology.Store, held map[string]bool) []string {
	var faults []string
	for _, store := range stores {
		name := store.Name()
		if held[name] && store.Sizing == nil {
			continue
		}
		if store.Sizing == nil && store.Bound != nil {
			if store.Bound.Owner == "" || store.Bound.Source == "" {
				faults = append(faults, name+": its byte limit is a recorded bound that names no owner or no source")
			}
			continue
		}
		faults = append(faults, sizingFaults(store)...)
	}
	return faults
}

func TestEveryNewStoreRowNamesTheSourceOfEachNumber(t *testing.T) {
	t.Parallel()
	readings, _ := measured(t)
	held := heldFor7Days(readings)
	table := append(topology.Declared(), topology.SessionConsumersInput())
	found := newStoreFaults(table, held)
	if len(found) > 0 {
		t.Errorf("rows sized by their stated input leave a number unknown or without its source:\n%s", strings.Join(found, "\n"))
	}
	listener := "KV_" + topology.ListenerStateBucket
	proofs := "KV_" + topology.DPoPProofBucket
	for _, control := range []struct {
		name, row string
		change    func(sizing *topology.Sizing)
		want      string
	}{
		{"its rate's source dropped", proofs, func(sizing *topology.Sizing) { sizing.Terms[0].Rate.Source = "" }, proofs + ": the rate of spent proofs names no source"},
		{"its rate's basis dropped", proofs, func(sizing *topology.Sizing) { sizing.Terms[0].Rate.Basis = "" }, proofs + ": the rate of spent proofs names no basis, today or ten times"},
		{"its hold barrier's cap's source dropped", listener, func(sizing *topology.Sizing) { sizing.Terms[len(sizing.Terms)-1].Count.Source = "" }, listener + ": the count of the hold barrier names no source"},
		{"an owed count's owner dropped", topology.ControlStream, func(sizing *topology.Sizing) { sizing.Terms[0].Count.Owed = "" }, topology.ControlStream + ": the count of " + rowNamed(t, topology.ControlStream).Sizing.Terms[0].What + " states no value and names no one who owes it"},
	} {
		changed := append(topology.Declared(), topology.SessionConsumersInput())
		control.change(changed[rowIndex(t, changed, control.row)].Sizing)
		if got := added(newStoreFaults(changed, held), found); !slices.Equal(got, []string{control.want}) {
			t.Errorf("control: with the %s row's %s the check adds %q, want %q", control.row, control.name, got, control.want)
		}
	}
	for _, control := range []struct {
		name, row string
		change    func(store *topology.Store)
		want      string
	}{
		{"its bound's source blanked", topology.CICopiesStream, func(store *topology.Store) { store.Bound.Source = "" },
			topology.CICopiesStream + ": its byte limit is a recorded bound that names no owner or no source"},
		{"its bound's source blanked", topology.CIReceiptsStream, func(store *topology.Store) { store.Bound.Source = "" },
			topology.CIReceiptsStream + ": its byte limit is a recorded bound that names no owner or no source"},
		{"its subject count's source blanked", topology.CIEventsStream, func(store *topology.Store) {
			subjects := *store.Subjects
			subjects.Source = ""
			store.Subjects = &subjects
		}, topology.CIEventsStream + ": the subject count names no source"},
		{"its input dropped beside its source", topology.ControlStream, func(store *topology.Store) { store.Sizing = nil },
			topology.ControlStream + " (INFRA-7052): states no input, the size of one message, its rate and how long the store holds it, each with its source"},
		{"its input dropped for a bound of its own", topology.ControlStream, func(store *topology.Store) {
			store.Sizing, store.Bound = nil, &topology.SourcedBound{Owner: store.Owner, Source: store.Source}
		}, ""},
	} {
		changed := append(topology.Declared(), topology.SessionConsumersInput())
		i := rowIndex(t, changed, control.row)
		bound := changed[i].Bound
		if bound != nil {
			copied := *bound
			changed[i].Bound = &copied
		}
		control.change(&changed[i])
		got := added(newStoreFaults(changed, held), found)
		if control.want == "" {
			if len(got) != 0 {
				t.Errorf("control: with the %s row's %s the check adds %q", control.row, control.name, got)
			}
			continue
		}
		if !slices.Equal(got, []string{control.want}) {
			t.Errorf("control: with the %s row's %s the check adds %q, want %q", control.row, control.name, got, control.want)
		}
	}
}

func limitFaults(stores []topology.Store, bytes map[string]*big.Rat, held map[string]bool) []string {
	var faults []string
	for _, store := range stores {
		name, limit := store.Name(), store.Config().MaxBytes
		fault := func(format string, args ...any) { faults = append(faults, name+": "+fmt.Sprintf(format, args...)) }
		var stated *big.Rat
		var owed bool
		if store.Sizing != nil {
			var missing []string
			stated, missing = sizingBytes(store.Sizing)
			owed = owedOnly(missing)
			if !owed {
				for _, why := range missing {
					fault("%s", why)
				}
			}
		}
		if limit <= 0 {
			if !owed {
				fault("declares no byte limit while its input owes nothing")
			}
			continue
		}
		if !held[name] {
			switch {
			case owed && keyed(store):
				if limit != floorBytes {
					fault("byte limit %d while a number of its input is owed, want the 64 MiB floor, %d", limit, int64(floorBytes))
				}
			case owed:
				fault("byte limit %d while a number of its input is owed: such a row declares none", limit)
			case stated == nil:
			case keyed(store):
				if want := max(int64(floorBytes), limitOver(stated)); limit != want {
					fault("byte limit %d, want ⌈its input at ten times, %s B, ÷ 0.5⌉, rounded up to a MiB, %d, or the 64 MiB floor where larger: %d", limit, stated.FloatString(0), limitOver(stated), want)
				}
			case limit < limitOver(stated):
				fault("byte limit %d, below ⌈its input at ten times, %s B, ÷ 0.5⌉, rounded up to a MiB, %d", limit, stated.FloatString(0), limitOver(stated))
			}
			continue
		}
		maximum, ok := bytes[name]
		if !ok {
			fault("production held it for 7 days, and the fixture holds no 7-day maximum of it")
			continue
		}
		ten := tenfold(maximum)
		switch {
		case stated != nil:
			if want := max(ten, limitOver(stated)); limit != want {
				fault("byte limit %d, want the larger of ⌈10 × %s B ÷ 0.5⌉ = %d and ⌈its input at ten times, %s B, ÷ 0.5⌉ = %d, each rounded up to a MiB", limit, maximum.FloatString(0), ten, stated.FloatString(0), limitOver(stated))
			}
		case maximum.Sign() == 0:
			if limit != floorBytes {
				fault("byte limit %d, want the 64 MiB floor of a store production holds at 0 bytes, %d", limit, int64(floorBytes))
			}
		default:
			if limit != ten {
				fault("byte limit %d, want ⌈10 × %s B ÷ 0.5⌉, rounded up to a MiB, %d", limit, maximum.FloatString(0), ten)
			}
		}
	}
	return faults
}

// Every finite byte limit is at least twice its stock at ten times today's load, so that ten times
// that stock fills at most half of it (dispatch://INFRA-7052/spec#b-storage-bytes, R1): ⌈10 × the
// 7-day maximum ÷ 0.5⌉ for a store production holds, ⌈the stated input at ten times ÷ 0.5⌉ for
// any other, each rounded up to a MiB, a keyed bucket at the 64 MiB floor where that is larger.
// The breaks it catches: a limit put back at ÷ 0.7, and a limit below twice its stock.
func TestEveryFiniteLimitHoldsTwiceItsTenTimesStock(t *testing.T) {
	t.Parallel()
	readings, _ := measured(t)
	bytes := map[string]*big.Rat{}
	for name, value := range readings["bytes"] {
		bytes[name] = exact(t, value)
	}
	held := heldFor7Days(readings)
	table := append(topology.Declared(), topology.SessionConsumersInput())
	found := limitFaults(table, bytes, held)
	if len(found) > 0 {
		t.Errorf("byte limits that do not keep their share free at ten times:\n%s", strings.Join(found, "\n"))
	}
	deliveries, missing := sizingBytes(rowNamed(t, topology.IntakeDeliveriesStream).Sizing)
	if missing != nil {
		t.Fatalf("the delivery stream's input cannot be read: %v", missing)
	}
	ciEvents := rowNamed(t, topology.CIEventsStream)
	if ciEvents.Sizing == nil {
		t.Fatalf("%s states no input", topology.CIEventsStream)
	}
	ciInput, missing := sizingBytes(ciEvents.Sizing)
	if missing != nil {
		t.Fatalf("the CI events stream's input cannot be read: %v", missing)
	}
	for _, control := range []struct {
		name, row string
		limit     func(limit int64) int64
	}{
		{"a MiB lower", topology.Stream, func(limit int64) int64 { return limit - mib }},
		{"a MiB lower", topology.CIEventsStream, func(limit int64) int64 { return limit - mib }},
		{"at its input ÷ 0.7", topology.CIEventsStream, func(int64) int64 { return atThirtyPercentFree(ciInput) }},
		{"at its input ÷ 0.7", topology.IntakeDeliveriesStream, func(int64) int64 { return atThirtyPercentFree(deliveries) }},
		{"at its input ÷ 0.7", "KV_" + topology.DPoPProofBucket, func(int64) int64 { return atThirtyPercentFree(big.NewRat(510*181*172, 1)) }},
		{"at ten times its 7-day maximum ÷ 0.7", "KV_" + topology.CIStateBucket, func(int64) int64 { return 16_231 * mib }},
		{"a MiB below twice its input", topology.IntakeDeliveriesStream, func(int64) int64 { return limitOver(deliveries) - mib }},
		{"a MiB below twice the copies of its age", topology.MailboxStream, func(limit int64) int64 { return limit - mib }},
		{"halved", "KV_" + topology.LegionAgentBucket, func(limit int64) int64 { return limit / 2 }},
		{"halved", "KV_" + topology.LastSeenBucket, func(limit int64) int64 { return limit / 2 }},
		{"set while its input is owed", topology.ControlStream, func(int64) int64 { return floorBytes }},
		{"taken away while its input owes nothing", "KV_" + topology.InterestBucket, func(int64) int64 { return 0 }},
	} {
		changed := append(topology.Declared(), topology.SessionConsumersInput())
		i := rowIndex(t, changed, control.row)
		setMaxBytes(&changed[i], control.limit(changed[i].Config().MaxBytes))
		if got := added(limitFaults(changed, bytes, held), found); len(got) != 1 || !strings.HasPrefix(got[0], control.row+": ") {
			t.Errorf("control: with %s's limit %s the check adds %q, want one fault of that row", control.row, control.name, got)
		}
	}
}

// ENVOY_MAILBOXES' input is every copy of the stream's age, read or not, since only that age ends
// one, and the writer holds' barriers: 35 million copies of 90 GB at ten times the load, so its byte
// limit is 180 GB and the barriers' room, in whole MiB. The breaks it catches are a sum of the unread
// copies alone, a hold time other than the row's age, a load taken as today's, and room in the input
// or the limit for anything else.
func TestTheMailboxLimitIsTwiceTheCopiesOfItsAge(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, topology.MailboxStream)
	config := row.Config()
	copies := row.Sizing.Terms[0]
	if copies.Rate == nil || copies.Rate.Basis != topology.TenTimes || copies.Hold == nil || copies.Hold.Value != "259200" || config.MaxAge != 259_200*time.Second {
		t.Fatalf("the session copies are counted as %+v over an age of %s, want a rate at ten times over the row's 72 hours", copies, config.MaxAge)
	}
	bytes, missing := sizingBytes(&topology.Sizing{Terms: []topology.Term{copies}})
	if missing != nil || bytes.Cmp(big.NewRat(90_000_000_000, 1)) != 0 {
		t.Errorf("the session copies hold %v B (%v), want 90,000,000,000", bytes, missing)
	}
	if count := new(big.Rat).Mul(exact(t, copies.Rate.Value), big.NewRat(259_200, 1)); count.Cmp(big.NewRat(35_000_000, 1)) != 0 {
		t.Errorf("the session copies are %s, want 35,000,000", count.FloatString(1))
	}
	if total, missing := sizingBytes(row.Sizing); missing != nil || total.Cmp(big.NewRat(90_000_000_000+294*92, 1)) != 0 {
		t.Errorf("the input holds %v B (%v), want the copies' 90,000,000,000 and 294 barriers of 92", total, missing)
	}
	if config.MaxBytes != 171_662*mib {
		t.Errorf("the byte limit is %d, want 180,000,653,312: twice the input, in whole MiB", config.MaxBytes)
	}
}

var spentProofRate = big.NewRat(510, 1)

func spentProofFaults(row topology.Store, retention, tenfoldLimit int64) []string {
	if row.Sizing == nil || len(row.Sizing.Terms) != 1 {
		return []string{"the row states no input of one term"}
	}
	term := row.Sizing.Terms[0]
	if term.Rate == nil || term.Hold == nil || term.Count != nil {
		return []string{"the input states no rate with a hold time"}
	}
	var faults []string
	fault := func(format string, args ...any) { faults = append(faults, fmt.Sprintf(format, args...)) }
	var rate *big.Rat
	if value, why := valueOf(term.Rate.Number); why != "" {
		fault("the rate %s", why)
	} else if ten, ok := atTenTimes(value, term.Rate.Basis); !ok {
		fault("the rate names no basis, today or ten times")
	} else if ten.Cmp(spentProofRate) != 0 {
		fault("the rate at ten times is %s writes a second, want 510", ten.FloatString(2))
	} else {
		rate = ten
	}
	hold, why := valueOf(*term.Hold)
	switch {
	case why != "":
		fault("the hold time %s", why)
		hold = nil
	case hold.Cmp(big.NewRat(retention, 1)) != 0:
		fault("the hold time is %s seconds, want the bucket's TTL, %d", hold.FloatString(0), retention)
		hold = nil
	}
	size, why := valueOf(term.Size)
	switch {
	case why != "":
		fault("the size of one stored proof %s", why)
	case term.Size.Query == "" || term.Size.EvaluatedAt.IsZero():
		fault("the size of one stored proof names no reading of Managed Prometheus, so nothing measured it")
		size = nil
	}
	if rate == nil || hold == nil || size == nil {
		return faults
	}
	bytes := new(big.Rat).Mul(rate, hold)
	input := limitOver(bytes.Mul(bytes, size))
	if got, want := row.Config().MaxBytes, max(input, tenfoldLimit); got != want {
		fault("byte limit %d, want ⌈510 × %d × %s B ÷ 0.5⌉ = %d, or ten times the measured bytes, %d, where larger: %d", got, retention, size.FloatString(3), input, tenfoldLimit, want)
	}
	return faults
}

func TestTheSpentProofLimitHoldsTenTimesTodaysRequestRate(t *testing.T) {
	t.Parallel()
	retention := 2*ciphertoken.ProofClockSkew + ciphertoken.ProofLifespan + time.Minute
	name := "KV_" + topology.DPoPProofBucket
	row := rowNamed(t, name)
	if row.Bucket.TTL != retention {
		t.Fatalf("%s keeps a proof %s, want the listener's spent-proof retention, 2 × %s + %s + 1m = %s", name, row.Bucket.TTL, ciphertoken.ProofClockSkew, ciphertoken.ProofLifespan, retention)
	}
	seconds := int64(retention / time.Second)
	readings, at := measured(t)
	tenfoldLimit := tenfold(exact(t, readings["bytes"][name]))
	if found := spentProofFaults(row, seconds, tenfoldLimit); len(found) > 0 {
		t.Errorf("%s does not hold 510 writes a second at ten times:\n%s", name, strings.Join(found, "\n"))
	}
	standIn := func(basis topology.Basis) topology.Store {
		row := rowNamed(t, name)
		row.Sizing.Terms[0].Size = topology.Number{Value: "100", Source: "a stand-in of this test", Query: "a stand-in query", EvaluatedAt: at}
		row.Sizing.Terms[0].Rate.Basis = basis
		setMaxBytes(&row, max(limitOver(big.NewRat(510*seconds*100, 1)), tenfoldLimit))
		return row
	}
	if got := spentProofFaults(standIn(topology.TenTimes), seconds, tenfoldLimit); len(got) > 0 {
		t.Fatalf("control: a stand-in size at its rule's limit is named %q", got)
	}
	if got := spentProofFaults(standIn(topology.Today), seconds, tenfoldLimit); len(got) == 0 {
		t.Error("control: 510 writes a second taken as today's, so ten times again, passes the check")
	}
}
