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

// fill is the share of a byte limit that ten times its load may fill: 70%, so that 30% stays free
// (R1).
var fill = big.NewRat(7, 10)

// floorBytes is the byte limit of a row production holds at 0 bytes: 64 MiB.
const floorBytes = 64 * mib

// limitOver is ⌈bytes ÷ 0.7⌉, rounded up to a whole MiB, computed exactly.
func limitOver(bytes *big.Rat) int64 {
	mibs := new(big.Rat).Quo(bytes, fill)
	mibs.Quo(mibs, big.NewRat(mib, 1))
	whole := new(big.Int).Quo(mibs.Num(), mibs.Denom())
	if new(big.Int).Mul(whole, mibs.Denom()).Cmp(mibs.Num()) != 0 {
		whole.Add(whole, big.NewInt(1))
	}
	return whole.Int64() * mib
}

// tenfold is the byte limit of a store whose 7-day maximum is bytes: ⌈10 × bytes ÷ 0.7⌉, rounded up
// to a whole MiB.
func tenfold(bytes *big.Rat) int64 { return limitOver(new(big.Rat).Mul(bytes, big.NewRat(10, 1))) }

// valueOf is n's value as an exact number, or why it has none: an empty value, with who owes it,
// or a value that is no number of zero or more.
func valueOf(n topology.Number) (*big.Rat, string) {
	if n.Value == "" {
		if n.Owed == "" {
			return nil, "states no value and names no one who owes it"
		}
		return nil, "states no value: owed by " + n.Owed
	}
	value, ok := new(big.Rat).SetString(n.Value)
	if !ok || value.Sign() < 0 {
		return nil, "states " + strconv.Quote(n.Value) + ", which is no number of zero or more"
	}
	return value, ""
}

// atTenTimes is rate at ten times today's load by its basis: ten times a rate of today's, a rate
// at ten times as it is, and false for a rate that names no basis.
func atTenTimes(rate *big.Rat, basis topology.Basis) (*big.Rat, bool) {
	switch basis {
	case topology.Today:
		return new(big.Rat).Mul(rate, big.NewRat(10, 1)), true
	case topology.TenTimes:
		return rate, true
	}
	return nil, false
}

// sizingBytes is the bytes sizing holds at ten times today's load: for a stated population, its
// bytes at ten times; for terms, the sum over them of each size times its count (its rate at ten
// times times its hold time, or its count) times its history depth where it states one; or nil
// with each number it cannot read named.
func sizingBytes(sizing *topology.Sizing) (*big.Rat, []string) {
	if population := sizing.Population; population != nil {
		if len(sizing.Terms) > 0 {
			return nil, []string{"the input states both terms and a population"}
		}
		bytes, why := valueOf(population.TenTimes.Bytes)
		if why != "" {
			return nil, []string{"the ten-times bytes of the population " + why}
		}
		return bytes, nil
	}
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

// setMaxBytes sets store's byte limit to limit, on a copy of its configuration.
func setMaxBytes(store *topology.Store, limit int64) {
	switch {
	case store.Bucket != nil:
		bucket := *store.Bucket
		bucket.MaxBytes = limit
		store.Bucket = &bucket
	case store.ObjectStore != nil:
		object := *store.ObjectStore
		object.MaxBytes = limit
		store.ObjectStore = &object
	default:
		stream := *store.Stream
		stream.MaxBytes = limit
		store.Stream = &stream
	}
}

// rowIndex is the index in stores of the row whose stream is name.
func rowIndex(t *testing.T, stores []topology.Store, name string) int {
	t.Helper()
	i := slices.IndexFunc(stores, func(store topology.Store) bool { return store.Name() == name })
	if i < 0 {
		t.Fatalf("the table holds no row %s", name)
	}
	return i
}

// added are the entries of got that base does not hold, so that a control reads only what it adds
// to a check that already names a missing input.
func added(got, base []string) []string {
	var extra []string
	for _, fault := range got {
		if !slices.Contains(base, fault) {
			extra = append(extra, fault)
		}
	}
	return extra
}

// keyedBuckets are the keyed buckets of decision 48, which production does not hold: each states
// its input as a bound on every key it keeps, each term with its keys' largest record, its history
// depth, and its keys' rate and retention or the code's cap on them.
var keyedBuckets = []string{topology.ListenerStateBucket, topology.LastSeenBucket, topology.SessionConsumersBucket, topology.PrivateProjectsBucket, "legion_tasks"}

// keyed reports whether store is the row of one of keyedBuckets.
func keyed(store topology.Store) bool {
	return store.Bucket != nil && slices.Contains(keyedBuckets, store.Bucket.Bucket)
}

// sizingFaults names each number of store's stated input that is not known or names no source,
// each rate that names no basis, a count limit that the input does not state with INFRA-8421's
// spec at version as its source, for a keyed bucket (keyed) each term that states no history depth
// or another than the bucket's History, and for a stated population (populationFaults) its own.
func sizingFaults(store topology.Store, version string) []string {
	name, sizing := store.Name(), store.Sizing
	if sizing == nil {
		return []string{fmt.Sprintf("%s (%s): states no input, the size of one message, its rate and how long the store holds it, each with its source", name, store.Owner)}
	}
	var faults []string
	add := func(format string, args ...any) { faults = append(faults, name+": "+fmt.Sprintf(format, args...)) }
	named := func(label string, n topology.Number) {
		if _, why := valueOf(n); why != "" {
			add("%s %s", label, why)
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
	switch {
	case sizing.Population != nil && len(sizing.Terms) > 0:
		add("the input states both terms and a population")
	case sizing.Population != nil:
		populationFaults(store, *sizing.Population, named, add)
	case len(sizing.Terms) == 0:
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
	if store.Stream != nil && store.Stream.MaxMsgs > 0 {
		switch count := sizing.MaxMsgs; {
		case count == nil:
			add("states no source of its count limit, %d messages", store.Stream.MaxMsgs)
		case count.Value != strconv.FormatInt(store.Stream.MaxMsgs, 10):
			add("states its count limit as %q, its stream %d", count.Value, store.Stream.MaxMsgs)
		case !strings.Contains(count.Source, "INFRA-8421") || !strings.Contains(count.Source, "version "+version):
			add("names %q as its count limit's source, not INFRA-8421's spec version %s", count.Source, version)
		}
	}
	return faults
}

// populationFaults names, through named and add, each fault of population, store's stated
// population: its window, and its messages, bytes and subjects today and at ten times, each not
// known or naming no source (named); a population of a store that is no stream; a window other than
// the stream's age, or a stream whose duplicate window is not that age, so that the ten-times
// messages are not the ids its duplicate window holds; and messages, bytes or subjects fewer at ten
// times than today.
func populationFaults(store topology.Store, population topology.Population, named func(string, topology.Number), add func(string, ...any)) {
	named("the window of the population", population.Window)
	loads := []struct {
		label string
		today topology.Number
		ten   topology.Number
	}{
		{"messages", population.Today.Messages, population.TenTimes.Messages},
		{"bytes", population.Today.Bytes, population.TenTimes.Bytes},
		{"subjects", population.Today.Subjects, population.TenTimes.Subjects},
	}
	for _, load := range loads {
		named("today's "+load.label+" of the population", load.today)
		named("the ten-times "+load.label+" of the population", load.ten)
		today, whyToday := valueOf(load.today)
		ten, whyTen := valueOf(load.ten)
		if whyToday == "" && whyTen == "" && ten.Cmp(today) < 0 {
			add("the population holds %s %s at ten times, fewer than today's %s", load.ten.Value, load.label, load.today.Value)
		}
	}
	if store.Stream == nil {
		add("states a population, which only a stream states")
		return
	}
	age := strconv.FormatInt(int64(store.Stream.MaxAge/time.Second), 10)
	if population.Window.Value != "" && population.Window.Value != age {
		add("the window of the population is %s s, not the stream's age, %s s", population.Window.Value, age)
	}
	if store.Stream.Duplicates != store.Stream.MaxAge {
		add("its duplicate window %s is not its age %s, so the population's ten-times messages are not the ids that window holds", store.Stream.Duplicates, store.Stream.MaxAge)
	}
}

// heldFor7Days are the stores the fixture's readings hold for the whole 7 days: each with a sample
// in the hour that began them (windowStartBytes).
func heldFor7Days(readings map[string]map[string]string) map[string]bool {
	held := map[string]bool{}
	for name := range readings["windowStartBytes"] {
		held[name] = true
	}
	return held
}

// newStoreFaults names the faults of sizingFaults in each row of stores whose limit comes from its
// stated input: each row production has not held for 7 days (held), each row that states one, and
// the CI revisions stream's and the spent proofs' rows in either class.
func newStoreFaults(stores []topology.Store, held map[string]bool, version string) []string {
	var faults []string
	for _, store := range stores {
		name := store.Name()
		if held[name] && store.Sizing == nil && name != topology.CIRevisionsStream && name != "KV_"+topology.DPoPProofBucket {
			continue
		}
		faults = append(faults, sizingFaults(store, version)...)
	}
	return faults
}

// Each row whose limit comes from its stated input names the size, the rate and the hold time of
// each part of it with their sources, and each rate with its basis, today or ten times: every row
// production has not held for 7 days (the windowStartBytes reading of
// testdata/measured-2026-12-10.json), every row that states an input, and the CI revisions
// stream's and the spent proofs' rows in either class. A part its owner bounds by a count names
// the count in place of the rate and the hold time. A stream that states its population whole,
// the CI events stream, names its window, and its messages, bytes and subjects today and at ten
// times, each with its source, over a window that is the stream's age and its duplicate window
// (populationFaults). Each stream with a count limit, intake's two queues, states it with
// INFRA-8421's spec as its source. Each keyed bucket of decision 48 (keyedBuckets) names, for each
// part, its keys' largest record, the bucket's history depth, and its keys' rate and retention or
// the code's cap on them, each with its source. A number not known yet fails, naming who owes it,
// and so does a row that states no input. The controls drop the source of the revisions row's
// rate, as storage-v-bytes' negative control does, the basis of that rate, the source of the cap
// on the listener state bucket's hold barrier, the source of the CI events stream's bytes at ten
// times, and the source of its subjects at ten times, as storage-v-memory's negative control does,
// and the check names each.
func TestEveryNewStoreRowNamesTheSourceOfEachNumber(t *testing.T) {
	t.Parallel()
	readings, _ := measured(t)
	held := heldFor7Days(readings)
	version, _ := intakeSpecs(t)
	found := newStoreFaults(topology.Declared(), held, version)
	if len(found) > 0 {
		t.Errorf("rows sized by their stated input leave a number unknown or without its source:\n%s", strings.Join(found, "\n"))
	}
	listener := "KV_" + topology.ListenerStateBucket
	for _, control := range []struct {
		name, row string
		change    func(sizing *topology.Sizing)
		want      string
	}{
		{"its rate's source dropped", topology.CIRevisionsStream, func(sizing *topology.Sizing) { sizing.Terms[0].Rate.Source = "" }, topology.CIRevisionsStream + ": the rate of revisions names no source"},
		{"its rate's basis dropped", topology.CIRevisionsStream, func(sizing *topology.Sizing) { sizing.Terms[0].Rate.Basis = "" }, topology.CIRevisionsStream + ": the rate of revisions names no basis, today or ten times"},
		{"its hold barrier's cap's source dropped", listener, func(sizing *topology.Sizing) { sizing.Terms[len(sizing.Terms)-1].Count.Source = "" }, listener + ": the count of the hold barrier names no source"},
		{"ten-times bytes' source dropped", topology.CIEventsStream, func(sizing *topology.Sizing) { sizing.Population.TenTimes.Bytes.Source = "" }, topology.CIEventsStream + ": the ten-times bytes of the population names no source"},
		{"ten-times subjects' source dropped", topology.CIEventsStream, func(sizing *topology.Sizing) { sizing.Population.TenTimes.Subjects.Source = "" }, topology.CIEventsStream + ": the ten-times subjects of the population names no source"},
	} {
		changed := topology.Declared()
		control.change(changed[rowIndex(t, changed, control.row)].Sizing)
		if got := added(newStoreFaults(changed, held, version), found); !slices.Equal(got, []string{control.want}) {
			t.Errorf("control: with the %s row's %s the check adds %q, want %q", control.row, control.name, got, control.want)
		}
	}
}

// limitFaults names each row of stores whose byte limit breaks R1's rule over bytes, the 7-day
// maxima of the stores production held for 7 days (held). Such a row takes ⌈10 × its maximum ÷
// 0.7⌉, rounded up to a MiB, or the 64 MiB floor where its maximum is 0; and a row of them that
// states an input, the CI revisions stream or the spent proofs, takes the larger of that and ⌈its
// input at ten times ÷ 0.7⌉. A keyed bucket of decision 48 (keyed) takes ⌈its input at ten times ÷
// 0.7⌉, rounded up to a MiB, or the 64 MiB floor where that is smaller; every other row that
// states an input takes at least ⌈its input at ten times ÷ 0.7⌉, rounded up to a MiB; a row that
// states none is newStoreFaults'.
func limitFaults(stores []topology.Store, bytes map[string]*big.Rat, held map[string]bool) []string {
	var faults []string
	for _, store := range stores {
		name, limit := store.Name(), store.Config().MaxBytes
		fault := func(format string, args ...any) { faults = append(faults, name+": "+fmt.Sprintf(format, args...)) }
		var stated *big.Rat
		if store.Sizing != nil {
			var missing []string
			stated, missing = sizingBytes(store.Sizing)
			for _, why := range missing {
				fault("%s", why)
			}
		}
		if !held[name] {
			switch {
			case stated == nil:
			case keyed(store):
				if want := max(int64(floorBytes), limitOver(stated)); limit != want {
					fault("byte limit %d, want ⌈its input at ten times, %s B, ÷ 0.7⌉, rounded up to a MiB, %d, or the 64 MiB floor where larger: %d", limit, stated.FloatString(0), limitOver(stated), want)
				}
			case limit < limitOver(stated):
				fault("byte limit %d, below ⌈its input at ten times, %s B, ÷ 0.7⌉, rounded up to a MiB, %d", limit, stated.FloatString(0), limitOver(stated))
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
		case store.Sizing != nil && stated == nil:
			if limit < ten {
				fault("byte limit %d, below ⌈10 × %s B ÷ 0.7⌉, rounded up to a MiB, %d", limit, maximum.FloatString(0), ten)
			}
		case stated != nil:
			if want := max(ten, limitOver(stated)); limit != want {
				fault("byte limit %d, want the larger of ⌈10 × %s B ÷ 0.7⌉ = %d and ⌈its input at ten times, %s B, ÷ 0.7⌉ = %d, each rounded up to a MiB", limit, maximum.FloatString(0), ten, stated.FloatString(0), limitOver(stated))
			}
		case maximum.Sign() == 0:
			if limit != floorBytes {
				fault("byte limit %d, want the 64 MiB floor of a store production holds at 0 bytes, %d", limit, int64(floorBytes))
			}
		default:
			if limit != ten {
				fault("byte limit %d, want ⌈10 × %s B ÷ 0.7⌉, rounded up to a MiB, %d", limit, maximum.FloatString(0), ten)
			}
		}
	}
	return faults
}

// Each byte limit keeps 30% of itself free at ten times its load (R1), over the 7-day maxima of
// testdata/measured-2026-12-10.json (limitFaults): a row production has held for 7 days takes
// ⌈10 × its maximum ÷ 0.7⌉, rounded up to a MiB, or the 64 MiB floor where its maximum is 0, and
// the two rows sized by a rate the larger of that and their stated input's; a keyed bucket of
// decision 48 ⌈its input at ten times ÷ 0.7⌉ or the 64 MiB floor where that is smaller; every
// other row with a stated input at least ⌈its input at ten times ÷ 0.7⌉. A number of an input not
// known yet fails, naming who owes it. The controls lower the notification stream's limit by a
// MiB, put the delivery stream's and the CI events stream's a MiB below their inputs ÷ 0.7, and
// halve the Legion agent registry's floor and the last-seen bucket's, and the check names each
// row.
func TestEachLimitHoldsTenTimesItsMeasuredBytesWithThirtyPercentFree(t *testing.T) {
	t.Parallel()
	readings, _ := measured(t)
	bytes := map[string]*big.Rat{}
	for name, value := range readings["bytes"] {
		bytes[name] = exact(t, value)
	}
	held := heldFor7Days(readings)
	found := limitFaults(topology.Declared(), bytes, held)
	if len(found) > 0 {
		t.Errorf("byte limits that do not keep 30%% free at ten times:\n%s", strings.Join(found, "\n"))
	}
	deliveries, missing := sizingBytes(rowNamed(t, topology.IntakeDeliveriesStream).Sizing)
	if missing != nil {
		t.Fatalf("the delivery stream's input cannot be read: %v", missing)
	}
	ciEvents, missing := sizingBytes(rowNamed(t, topology.CIEventsStream).Sizing)
	if missing != nil {
		t.Fatalf("the CI events stream's population cannot be read: %v", missing)
	}
	for _, control := range []struct {
		name, row string
		limit     func(limit int64) int64
	}{
		{"a MiB lower", topology.Stream, func(limit int64) int64 { return limit - mib }},
		{"a MiB below its input ÷ 0.7", topology.IntakeDeliveriesStream, func(int64) int64 { return limitOver(deliveries) - mib }},
		{"a MiB below its population ÷ 0.7", topology.CIEventsStream, func(int64) int64 { return limitOver(ciEvents) - mib }},
		{"halved", "KV_" + topology.LegionAgentBucket, func(limit int64) int64 { return limit / 2 }},
		{"halved", "KV_" + topology.LastSeenBucket, func(limit int64) int64 { return limit / 2 }},
	} {
		changed := topology.Declared()
		i := rowIndex(t, changed, control.row)
		setMaxBytes(&changed[i], control.limit(changed[i].Config().MaxBytes))
		if got := added(limitFaults(changed, bytes, held), found); len(got) != 1 || !strings.HasPrefix(got[0], control.row+": ") {
			t.Errorf("control: with %s's limit %s the check adds %q, want one fault of that row", control.row, control.name, got)
		}
	}
}

// spentProofRate is R1's write rate of the spent proofs at ten times today's requests.
var spentProofRate = big.NewRat(510, 1)

// spentProofFaults names each way row, the spent proofs', breaks R1's input: one term of 510 writes
// a second at ten times, held for retention seconds, of the size of one stored proof that a reading
// of Managed Prometheus measured; and a byte limit of ⌈510 × retention × that size ÷ 0.7⌉, rounded up
// to a MiB, or tenfoldLimit, ten times its measured bytes, where that is larger.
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
		fault("the hold time is %s seconds, want spentProofRetention's %d", hold.FloatString(0), retention)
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
		fault("byte limit %d, want ⌈510 × %d × %s B ÷ 0.7⌉ = %d, or ten times the measured bytes, %d, where larger: %d", got, retention, size.FloatString(3), input, tenfoldLimit, want)
	}
	return faults
}

// The spent proofs' bucket holds the write each request makes once INFRA-6428 removes the shared
// token (R1): its row's input is 510 writes a second at ten times, held for spentProofRetention,
// 181 seconds on main (2 × ciphertoken.ProofClockSkew + ciphertoken.ProofLifespan + 1 minute), of
// the measured size of one stored proof, and its byte limit is ⌈510 × 181 × that size ÷ 0.7⌉,
// rounded up to a MiB, or ten times its measured bytes ÷ 0.7 where that is larger. No read has
// measured that size yet, so the check names the read the row owes until one does. On a copy of the
// row with a stand-in measured size and the limit of its rule, the check passes; the control states
// the rate of 510 as today's, so that the input takes ten times it again, and fails.
func TestTheSpentProofLimitHoldsTenTimesTodaysRequestRate(t *testing.T) {
	t.Parallel()
	retention := ciphertoken.SpentProofRetention
	if want := 2*ciphertoken.ProofClockSkew + ciphertoken.ProofLifespan + time.Minute; retention != want || retention != 181*time.Second {
		t.Fatalf("spentProofRetention is %s, want 2 × %s + %s + 1m = 181s", retention, ciphertoken.ProofClockSkew, ciphertoken.ProofLifespan)
	}
	seconds := int64(retention / time.Second)
	name := "KV_" + topology.DPoPProofBucket
	readings, at := measured(t)
	tenfoldLimit := tenfold(exact(t, readings["bytes"][name]))
	if found := spentProofFaults(rowNamed(t, name), seconds, tenfoldLimit); len(found) > 0 {
		t.Errorf("%s does not hold 510 writes a second at ten times:\n%s", name, strings.Join(found, "\n"))
	}

	// standIn is a fresh copy of the row with a measured size of 100 B, a stand-in of this test,
	// and the limit its rule gives over it, its rate's basis basis.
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
