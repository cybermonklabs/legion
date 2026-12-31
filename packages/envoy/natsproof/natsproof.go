// Package natsproof proves that every server of a hub runs the accounts that the hub's file declares.
//
// A server can run other accounts than its file holds: it has not reloaded yet, or nats-server met an
// error while it took the accounts in at a reload, which it drops. So neither the file nor the name
// that a server gives of it is enough, and the package asks each server for its accounts. Compare
// holds them against the file, and Prove writes the result of a full match where the provisioning
// looks for it before it opens a store.
//
// nats-server's own code reads the file here, in a server of this process that no client can reach.
// So both sides have one form: the entries that a server adds to each account by itself, its default
// values and the way it sums the weights of a mapping. The package holds no list of them. A grant or
// layout package links no nats-server and so cannot hold the comparison.
package natsproof

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/natscensus"
)

const (
	// ProofsConfigMap is the name of the ConfigMap that holds the proof.
	ProofsConfigMap = "envoy-deny-proofs"
	// LayoutKey is the key of the proof: the digest natslayout.DeclaredGraphDigestOf of the file whose
	// accounts every server was last shown to run. A ConfigMap without it holds no proof.
	LayoutKey = "layout"
	// LayoutRunKey is a random value of the run that last removed LayoutKey. Kubernetes keeps an
	// object's version where a write changes nothing, so without the value two runs that both find no
	// LayoutKey would hold one version, and the older could write its proof after the newer one failed.
	LayoutRunKey = "layout-run"
	// ApartKey is the key of a second proof, that no client is left in the global account but those of the
	// hub itself. Its value is that of LayoutKey when it was written, and it counts only while LayoutKey is the
	// digest of the hub's file.
	ApartKey = "apart"
	// ApartRunKey is to ApartKey what LayoutRunKey is to LayoutKey.
	ApartRunKey = "apart-run"
)

// ErrDiffers marks the refusal of a hub of which a server runs other accounts than the file declares,
// or another file. Every other error of Compare and Prove says that the comparison could not be made.
var ErrDiffers = errors.New("natsproof: a server does not run the accounts of the hub's file")

// Hub is what a comparison reads of a hub. Servers are the names of its servers. File is the auth.conf
// that its ConfigMap holds now. Read is the accounts of each server, as natscensus.ReadAccounts or
// another reader of the servers gives them: every account that a server lists with every field of its
// answer, and what the server said of itself before the first answer and after the last. Beside an
// error it gives what each server said of itself as far as the read got, also where ctx ended.
// Proofs is the access to ProofsConfigMap, which Compare does not use.
type Hub struct {
	Servers []string
	File    func(ctx context.Context) ([]byte, error)
	Read    func(ctx context.Context) ([]natscensus.ServerAccounts, error)
	Proofs  Proofs

	pause time.Duration
}

// Proofs reads and writes ProofsConfigMap. Update replaces the object's data and gives back the object
// as it then is. It refuses where the object's version is no longer object.Version, as Kubernetes
// does for an update that carries a resourceVersion.
type Proofs interface {
	Get(ctx context.Context) (ConfigMap, error)
	Update(ctx context.Context, object ConfigMap) (ConfigMap, error)
}

// ConfigMap is a ConfigMap's resourceVersion and data.
type ConfigMap struct {
	Version string
	Data    map[string]string
}

var proofKeys = []string{LayoutKey, ApartKey}

// HoldsProof is whether LayoutKey or ApartKey stands in c.
func (c ConfigMap) HoldsProof() bool {
	return slices.ContainsFunc(proofKeys, func(key string) bool {
		_, stands := c.Data[key]
		return stands
	})
}

const defaultPause = time.Second

var digestForm = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Compare refuses a hub unless each of hub.Servers runs exactly the accounts that the hub's file
// declares, and returns natslayout.DeclaredGraphDigestOf of that file. It touches no proof.
//
// It compares every account that the file or a server has, $G and $SYS among them: its exports, its
// imports, its mappings and whether it has JetStream, in both directions. At the end it reads the file
// again, which must not have changed.
//
// It compares only a complete reading: each of hub.Servers answered, no other server did, and each
// named the file by its natslayout.FileEntryKey before its first answer and after its last, and said
// the same of itself both times. A server takes a changed file a moment after the ConfigMap has it,
// so Compare reads again until ctx ends where a reading is not complete, and only then refuses. ctx
// must have a deadline.
//
// A difference counts once two looks at an account of a server, one after the other, show it, since a
// server that reloads has none of an account's entries for a moment. A look is a complete reading in
// which that account of that server can be read, and nothing else changes what the looks before it
// showed. Compare ends at the first complete reading after which no difference waits for a second look.
// A server that names another file runs it until it names the hub's again, and is refused for it also
// while another server does not answer or hub.Read fails. The refusal says all that stands at the end,
// whatever ends it, beside why the last reading could not be compared. Where the end of ctx cut that
// reading off, it says so of the one before. It is an ErrDiffers where a difference counts or a server
// runs another file, and names apart what one look alone showed.
//
// nats-server can read some files in more than one way, and does not show all of what it read. So
// Compare takes only a file in the forms that the hub component renders, and a mapping to one subject or
// to several with a weight each. In them each import names exactly one export of the file, and a subject
// is made of plain words and wildcards. Of the settings that the digest covers, a server's answers leave
// out response_threshold and leafnodes, for which only the name of the file speaks, as for everything
// that says who may sign in. The name also has to speak for what a server kept of an earlier file at a
// reload and no answer shows, such as a limit of $SYS. A server that has started on the file kept
// nothing. Compare needs a directory for temporary files.
//
// An error names each server, account and kind of difference, and no subject, since a crossing's can
// hold a reply address, a project or a machine.
func Compare(ctx context.Context, hub Hub) (digest string, err error) {
	if _, ok := ctx.Deadline(); !ok {
		return "", errors.New("natsproof: the comparison needs a context with a deadline, until which it waits for each server to run the hub's file")
	}
	if len(hub.Servers) == 0 {
		return "", errors.New("natsproof: could not compare: the hub has no server")
	}
	file, err := hub.File(ctx)
	if err != nil {
		return "", fmt.Errorf("natsproof: could not compare: read the hub's file: %w", err)
	}
	file = bytes.Clone(file)
	declared, err := declarationOf(file)
	if err != nil {
		return "", err
	}
	var readings []reading
	for {
		read, failure := hub.Read(ctx)
		next := declared.judge(hub.Servers, read, failure)
		cutOff := ctx.Err() != nil && errors.Is(failure, ctx.Err())
		if cutOff && len(readings) > 0 {
			next.cause = cmp.Or(readings[len(readings)-1].cause, next.cause)
		}
		now, err := hub.File(ctx)
		if err == nil && !bytes.Equal(now, file) {
			return "", errors.New("natsproof: could not compare: the hub's file changed while the servers were read")
		}
		if err != nil && !cutOff {
			next.cause = beside(next.cause, fmt.Errorf("read the hub's file again: %w", err))
		}
		readings = append(readings, next)
		stands := standingAfter(readings)
		if stands.settled && stands.err == nil {
			return declared.digest, nil
		}
		if stands.settled || err != nil || clock.Real().Sleep(ctx, cmp.Or(hub.pause, defaultPause)) != nil || ctx.Err() != nil {
			return "", stands.err
		}
	}
}

// Prove compares as Compare does and, only on a full match, writes the digest under LayoutKey. It
// removes the key first, before it reads anything of the hub, so the key stands only where the last
// comparison passed: a file can come back after another one that a server never took, and an old proof
// of it with it. A run that began before another one cannot write once the other has begun.
func Prove(ctx context.Context, hub Hub) (digest string, err error) {
	run, err := Remove(ctx, hub.Proofs)
	if err != nil {
		return "", err
	}
	if digest, err = Compare(ctx, hub); err != nil {
		return "", err
	}
	if err := Write(ctx, hub.Proofs, run, digest); err != nil {
		return "", err
	}
	return digest, nil
}

// Run is one run, from its Remove to its Write. Mark is the value that it gave LayoutRunKey, which stands
// beside the proof of this run for as long as it is there.
type Run struct{ Mark string }

// Remove takes the proof out of ProofsConfigMap, for the start of a run, and returns what the run's
// Write names.
func Remove(ctx context.Context, proofs Proofs) (Run, error) {
	object, err := proofs.Get(ctx)
	if err != nil {
		return Run{}, fmt.Errorf("natsproof: remove the proof: read %s: %w", ProofsConfigMap, err)
	}
	if object, err = takeOut(ctx, proofs, object, LayoutKey); err != nil {
		return Run{}, fmt.Errorf("natsproof: remove the proof from %s: %w", ProofsConfigMap, err)
	}
	if object.Version == "" {
		return Run{}, fmt.Errorf("natsproof: remove the proof: %s has no version, so no write of the proof could be refused", ProofsConfigMap)
	}
	return Run{Mark: object.Data[LayoutRunKey]}, nil
}

// Withdraw takes LayoutKey and ApartKey out of ProofsConfigMap, for a hub whose servers are about to
// restart: neither proof says anything of a server that has restarted. A run whose Remove came before it
// cannot write its proof any more. It writes nothing where neither key stands and no run ever began.
func Withdraw(ctx context.Context, proofs Proofs) error {
	object, err := proofs.Get(ctx)
	if err != nil {
		return fmt.Errorf("natsproof: withdraw the proofs: read %s: %w", ProofsConfigMap, err)
	}
	if _, began := object.Data[LayoutRunKey]; !began && !object.HoldsProof() {
		return nil
	}
	object.Data = WithoutApart(object.Data)
	if _, err := takeOut(ctx, proofs, object, LayoutKey); err != nil {
		return fmt.Errorf("natsproof: withdraw the proofs from %s: %w", ProofsConfigMap, err)
	}
	return nil
}

func takeOut(ctx context.Context, proofs Proofs, object ConfigMap, keys ...string) (ConfigMap, error) {
	data := map[string]string{}
	maps.Copy(data, object.Data)
	for _, key := range keys {
		delete(data, key)
	}
	data[LayoutRunKey] = rand.Text()
	return proofs.Update(ctx, ConfigMap{Version: object.Version, Data: data})
}

// Write puts digest, which Compare returned, into ProofsConfigMap as the proof. It refuses where another
// run has begun since the Remove that returned run, or the proofs were withdrawn, and a text that is no
// digest, such as the empty one that Compare returns with an error. A record that somebody else wrote there
// meanwhile stays, and so do a proof and a record written in the same moment: the update is refused then.
func Write(ctx context.Context, proofs Proofs, run Run, digest string) error {
	if !digestForm.MatchString(digest) {
		return errors.New("natsproof: write the proof: it is no digest of a file's accounts, so no comparison passed")
	}
	object, err := proofs.Get(ctx)
	if err != nil {
		return fmt.Errorf("natsproof: write the proof: read %s: %w", ProofsConfigMap, err)
	}
	if run.Mark == "" || object.Data[LayoutRunKey] != run.Mark {
		return fmt.Errorf("natsproof: write the proof: the mark of this run is gone from %s, so another run may have begun", ProofsConfigMap)
	}
	data := maps.Clone(object.Data)
	data[LayoutKey] = digest
	if _, err := proofs.Update(ctx, ConfigMap{Version: object.Version, Data: data}); err != nil {
		return fmt.Errorf("natsproof: write the proof to %s: %w", ProofsConfigMap, err)
	}
	return nil
}
