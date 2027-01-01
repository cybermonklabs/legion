package mergestate

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A listener whose streams its operator makes (bus.StreamsOperatorMadeEnvVar) leaves an existing
// merge-state bucket as its operator configured it (Open). A bucket with the configuration of a
// build before receipts has no per-message TTLs, so the server refuses every receipt
// (KV.PutExpiring). There the listener applies each delivery as that build did: Observe answers no
// error, so the webhook handler accepts the delivery and the redelivery sweep finds no failed
// delivery to ask GitHub for again; it reads and writes no receipt and holds no delivery in flight
// on the record; and a delivery GitHub sends again is owed again. The control row is the same
// bucket after an Open that is not operator-made, which gives it per-message TTLs: there the
// delivery's receipt is written, the record holds the delivery in flight, and a repeat of the
// delivery is not owed again. Fails on an Observe that writes a receipt whatever the bucket's
// configuration, where the first row's delivery fails with the server's refusal of the receipt.
func TestAnOperatorMadeBucketWithoutMessageTTLsAcceptsADeliveryWithoutItsReceipt(t *testing.T) {
	for _, row := range []struct {
		name         string
		operatorMade bool
		// receipt says whether the bucket allows per-message TTLs and so keeps the receipt.
		receipt bool
		// inFlight is the deliveries the record holds in flight after the first delivery.
		inFlight int
		// repeatSeq is the record's OwedSeq after the delivery comes a second time.
		repeatSeq uint64
	}{
		{name: "an operator-made bucket with the configuration of a build before receipts", operatorMade: true, receipt: false, inFlight: 0, repeatSeq: 2},
		{name: "the same bucket after an Open that gave it per-message TTLs", operatorMade: false, receipt: true, inFlight: 1, repeatSeq: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			url := testnats.URL(t)
			admin := connectMergeState(t, url)
			if err := openAsEarlierBuilds(t.Context(), admin, 1); err != nil {
				t.Fatal(err)
			}
			environment := noEnvironment
			if row.operatorMade {
				environment = operatorMade
			}
			client := connect(t, url, environment)
			if err := Open(t.Context(), client, 1); err != nil {
				t.Fatalf("open the merge-state bucket: %v", err)
			}
			if got := mergeStateInfo(t, admin).Config.AllowMsgTTL; got != row.receipt {
				t.Fatalf("UNKNOWN: the bucket allows per-message TTLs %t after Open, want %t", got, row.receipt)
			}

			bucket := &Bound{Client: client}
			listener := &Listener{Bucket: bucket, Subscribers: staticSubscribers{testPR: {"s1"}}}
			const delivery = "guid-operator-made"
			receiptSubject := "$KV." + bus.MergeStateBucket + "." + receiptKey(deliveryToken(delivery))
			record := func() Record {
				t.Helper()
				value, _, err := bucket.Get(Key(testPR))
				if err != nil {
					t.Fatalf("read the record of %v: %v", testPR, err)
				}
				r, err := decode(Key(testPR), value)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}

			if err := listener.Observe(t.Context(), delivery, "pull_request", pullRequestBody("synchronize", "open", "main")); err != nil {
				t.Fatalf("the delivery failed, so GitHub's redelivery sweep asks for it again: %v", err)
			}
			first := record()
			if !first.Owed || first.OwedSeq != 1 || len(first.InFlight) != row.inFlight {
				t.Fatalf("after the delivery the record is owed %t at OwedSeq %d with %d deliveries in flight, want owed at 1 with %d",
					first.Owed, first.OwedSeq, len(first.InFlight), row.inFlight)
			}
			_, err := admin.js.GetLastMsg(mergeStateStream, receiptSubject)
			if kept := err == nil; kept != row.receipt {
				t.Fatalf("the bucket keeps the delivery's receipt %t (%v), want %t", kept, err, row.receipt)
			}

			if err := listener.Observe(t.Context(), delivery, "pull_request", pullRequestBody("synchronize", "open", "main")); err != nil {
				t.Fatalf("the repeated delivery failed: %v", err)
			}
			if again := record(); again.OwedSeq != row.repeatSeq {
				t.Fatalf("after the repeated delivery the record's OwedSeq is %d, want %d", again.OwedSeq, row.repeatSeq)
			}
		})
	}
}
