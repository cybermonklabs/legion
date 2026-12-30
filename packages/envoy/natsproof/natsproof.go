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
)

// ErrDiffers marks the refusal of a hub of which a server runs other accounts than the file declares,
// or another file. Every other error of Compare and Prove says that the comparison could not be made.
var ErrDiffers = errors.New("natsproof: a server does not run the accounts of the hub's file")

// Hub is what a comparison reads of a hub. Servers are the names of its servers. File is the auth.conf
// that its ConfigMap holds now. Read is the accounts of each server, as natscensus.ReadAccounts or
// another reader of the servers gives them: every account that a server lists with every field of its
// answer, and what the server said of itself before the first answer and after the last. Proofs is
// the access to ProofsConfigMap, which Compare does not use.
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
// must have a deadline. A difference in the accounts counts once two complete readings, one after the
// other, show it on the same server, in the same account and of the same kind, since a server that
// reloads has none of an account's entries for a moment. While one reading alone has shown a
// difference, Compare reads again, so that its refusal names every difference that stays. Where ctx
// ends before that, the refusal names those apart, and is no ErrDiffers where it names no other. A
// difference that counts stays in the refusal until a complete reading does not show it.
//
// The answers of a server leave some settings of the file out. For response_threshold, leafnodes, the
// order in which an import places its wildcards and everything that says who may sign in, only the name
// of the file speaks. A file with any other setting that no answer shows is refused. So is one that
// nats-server does not read the same way each time, or shows only in part: two mappings of one account
// that overlap, an import that two exports match and none names exactly, a subject with a placeholder
// in a crossing or before a mapping, an import with a prefix and a to, and a mapping to an empty
// subject. Compare needs a directory for temporary files, and refuses an account whose name would lead
// out of it.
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
	var last error
	var seen standing
	for {
		read, err := hub.Read(ctx)
		switch {
		case err == nil:
			found := declared.judge(hub.Servers, read)
			seen = seen.after(found)
			refused := seen.refusal(found.otherFile, found.uncompared())
			now, err := hub.File(ctx)
			switch {
			case err != nil && ctx.Err() != nil && refused != nil:
				return "", refused
			case err != nil:
				return "", fmt.Errorf("natsproof: could not compare: read the hub's file again: %w", err)
			case !bytes.Equal(now, file):
				return "", errors.New("natsproof: could not compare: the hub's file changed while the servers were read")
			case refused == nil:
				return declared.digest, nil
			case found.complete() && len(seen.once) == 0:
				return "", refused
			}
			last = refused
		case ctx.Err() == nil || last == nil:
			last = seen.refusal(nil, fmt.Errorf("read the servers' accounts: %w", err))
		}
		if err := clock.Real().Sleep(ctx, cmp.Or(hub.pause, defaultPause)); err != nil || ctx.Err() != nil {
			return "", last
		}
	}
}

// Prove compares as Compare does and, only on a full match, writes the digest under LayoutKey. It
// removes the key first, before it reads anything of the hub, so the key stands only where the last
// comparison passed: a file can come back after another one that a server never took, and an old proof
// of it with it. A run that began before another one cannot write once the other has begun.
func Prove(ctx context.Context, hub Hub) (digest string, err error) {
	version, err := Remove(ctx, hub.Proofs)
	if err != nil {
		return "", err
	}
	if digest, err = Compare(ctx, hub); err != nil {
		return "", err
	}
	if err := Write(ctx, hub.Proofs, version, digest); err != nil {
		return "", err
	}
	return digest, nil
}

// Remove takes the proof out of ProofsConfigMap, for the start of a run, and returns the version that
// the run's Write names.
func Remove(ctx context.Context, proofs Proofs) (version string, err error) {
	object, err := proofs.Get(ctx)
	if err != nil {
		return "", fmt.Errorf("natsproof: remove the proof: read %s: %w", ProofsConfigMap, err)
	}
	data := map[string]string{}
	maps.Copy(data, object.Data)
	delete(data, LayoutKey)
	data[LayoutRunKey] = rand.Text()
	if object, err = proofs.Update(ctx, ConfigMap{Version: object.Version, Data: data}); err != nil {
		return "", fmt.Errorf("natsproof: remove the proof from %s: %w", ProofsConfigMap, err)
	}
	if object.Version == "" {
		return "", fmt.Errorf("natsproof: remove the proof: %s has no version, so no write of the proof could be refused", ProofsConfigMap)
	}
	return object.Version, nil
}

// Write puts digest, which Compare returned, into ProofsConfigMap as the proof. It refuses where the
// ConfigMap has changed since the Remove that returned version, and a text that is no digest, such as
// the empty one that Compare returns with an error.
func Write(ctx context.Context, proofs Proofs, version, digest string) error {
	if !digestForm.MatchString(digest) {
		return errors.New("natsproof: write the proof: it is no digest of a file's accounts, so no comparison passed")
	}
	object, err := proofs.Get(ctx)
	if err != nil {
		return fmt.Errorf("natsproof: write the proof: read %s: %w", ProofsConfigMap, err)
	}
	if version == "" || object.Version != version {
		return fmt.Errorf("natsproof: write the proof: %s has changed since this run removed the last proof, so another run may have begun", ProofsConfigMap)
	}
	data := map[string]string{}
	maps.Copy(data, object.Data)
	data[LayoutKey] = digest
	if _, err := proofs.Update(ctx, ConfigMap{Version: version, Data: data}); err != nil {
		return fmt.Errorf("natsproof: write the proof to %s: %w", ProofsConfigMap, err)
	}
	return nil
}
