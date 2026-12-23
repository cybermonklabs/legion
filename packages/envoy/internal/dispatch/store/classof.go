package store

import (
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
)

//go:generate go run ./cmd/sqlfunctions

// Class is the effect the transaction records for a statement or batch.
// Its classes are Read, Lock, Write, Copy, Batch and Bookkeeping.
type Class = sqlclass.Class

const (
	Read        = sqlclass.Read
	Lock        = sqlclass.Lock
	Write       = sqlclass.Write
	Copy        = sqlclass.Copy
	Batch       = sqlclass.Batch
	Bookkeeping = sqlclass.Bookkeeping
)

// The statement censuses at acca2ab8b1ac7490942272ea7c17d9684417ba1b,
// b3772561232c0cf2768b36519de72dcfc3494c1b, 13689649e6e099ac518de70f595ae76b19a9bb91,
// 966950dfdf8c625b4ddefa6cfa49d1659a14746a, feaa87185e4a551497ec04fb7a892b4fb8e0648d,
// dbb9341268dc979bb354e3b65a7d8ec88f2acca3 (with db4f03ef038099132ff57c7e46d7f631ca190777 and
// 55b3c73e06b985ed57e7167fdf6424bad44927d5) and 4d182c4498d23cf44bc35d1c04b7c5cbed513dd8 (with
// 7fbd7ec06433dc73780753a9903b7972d62a5ccf, 6dba9924b12b359d7c787c18780e20f468817494,
// 7f427931ec639e42b5f3cff75181588fa76b240e and 9c6c9f841e5d83e6cba3e1425c372e1faa5d7323),
// 09da202a16f8d825034bcabe39af618bad9b3143, 0e1f612f71249fca74d7f30c6fbc0ca8ce15d180,
// 282e0417cb8c05ebb671c46fe675516a9cc847e5, 81d228aa37bb590c4800322878e1ab12c1cb855a
// (with 096505990369f58a4e5f09577c9442be55af9cae and ec7fd839de520b3e05371a46fbf9afbddc6fc9bc),
// be9d77fc07ad18dad598a6a0b668051f2dfca1b9 (with b91352d331b6ca8831dbeb079121a838ef84fc9d),
// a62b01f52e49a35de57f54cba78328c4fd772dbf, and the merges of main
// 8e961beb11c11a026ebb7451afc514909a70033c (622eb499b88ec27c079d9b212504d0fed210160e, with
// ed11f3c2e85fd1e982c79ad64424ad6482bd0462), 049e1bb12952715b7c73b43205527ff503c3ebbb
// (95e64dc5f3daec19401f37926fd632f927cfb4bd), 4bbfe19f20eeb434ccbd6c113b7ef576b920be05
// (ba3092027a5969f9dc25d678f76036fbcd47f7bf), 24c187a8f3eab582f6855fa58e1ee995647621e4
// (1318f38f78d7ed4f0a46b498fe85d6faa083bd1b), 976cd88e15921d426577d38402f347fe4b63d36b
// (85da26db6ab322e64c11dc69938acfa6b2eababd), 8a5d2298094cc21c97cdf2264b1cd8ca73971246
// (a8fc8e813d4f65155532569eb65b4794c3619ef3), 3704c669ca48d55d9c440d48c657eb5989aa0c0f
// (823c44075eb0e4ab915b4df99c5bd1e4ef57f948), e1406d7c2db599fec9c590e69fcacfdd88fc0b37
// (37b99957d18b33e3a154dccc3bd2f1e7ac6be619), 53bafcde49d8104dbb07ea99b719f63d23e1293e
// (668ff97025e1a800b828329614f664effd83f831), ad514705991b18e8d0997ff5c80fca92e62a7c39
// (3c6d54063c388e83050ac7adbe6cad41d6b9c5b6), 4290530d76a4fcff11d8ce71aff0f060f816a792
// (90814ab634a11f9cd017da5c12a385b5b4b3d27f), ae8a2e6d06fc9f22e278847ed5f93dec48828279
// (cf7ed9c6967353d56188e098daba46b23688ca2c), ce5e30e7989318c62570aae89e738927e355656e
// (f76986f94fc99850d093a98d3d86e9cabe2a7d8d), the incremental censuses at
// 9849e6711c59eadb0f4af59c050f47e42adf6a65 and a3c5ff794f9745f1886e34e359ce6913cf909b25, and the
// census at 622c564ce2a6ba4b6d21bcadc2bd6a83ee3aac4d (tree 5660d62baa76b76efa070c51969f5c11a8de450f),
// with the text-only captures there of the tests its selection left out, and the captures at
// 74d4f024604ba9f872794e4430f0e5669bd45417 (tree 6a8f378c29a99aa127d3b7aa37747160873dc065) of a
// selection of the tests that send SQL the merges of main added or changed there, and of the tests
// of the savepoint's end, with the 10 texts that the tests the merge of main at b57518e8 adds or
// adapts send through the store and no census ran (tx_end_again_test.go, refs'
// TestACountFromAnOlderSnapshotNeverReplacesANewerOne and api's
// TestAKeyedStoreThatMakesItsVersionsPartitionLeavesTheKeyUnmarked), the 1 text that the test
// of ConnClosed, which the merge of the merge train's group sg3 adds, sends and no census ran,
// the 1 text that ImportSnapshot sends for the inbox read the merge of group sg6 adds (one
// record for every snapshot id), and the 1 text of the people store's membership read that
// measures the confirmation's age with clock_timestamp() (a census at 172aa18b95c8), counted
// 24,903 distinct texts sent by the server's tests (testdata/classof_sent.tsv.gz).
// The spec sets the bound at twice that count, with a minimum of 4,096.
const classCacheBound = max(4096, 2*24903)

var statementClasses = classCache{entries: make(map[string]statementClass)}

type statementClass struct {
	sqlclass.Result
	readOnlySetting string
}

type classCache struct {
	mu      sync.RWMutex
	entries map[string]statementClass
}

func (c *classCache) inspect(sql string) statementClass {
	c.mu.RLock()
	result, found := c.entries[sql]
	full := len(c.entries) == classCacheBound
	c.mu.RUnlock()
	if found {
		return result
	}
	result.Result = sqlclass.Inspect(sql, MigrationFunctionClass, nil)
	if result.Class == Read {
		result.readOnlySetting = asof.LeavesReadOnly(sql)
	}
	if !full {
		c.mu.Lock()
		if len(c.entries) < classCacheBound {
			c.entries[sql] = result
		}
		c.mu.Unlock()
	}
	return result
}

// ClassOf reads the SQL text alone. It does not send a statement or parse a function body at run time.
// Data-changing CTEs, known writing functions and unclassified statements are Write.
// Row, table and advisory locks are Lock.
// Writes confined to request_keys, request_key_steps and doc_conditional_edit_queue are Bookkeeping.
func ClassOf(sql string) Class { return statementClasses.inspect(sql).Class }

// TransactionControlError is a transaction command sent as SQL instead of through the transaction API.
type TransactionControlError struct{ Command string }

func (e *TransactionControlError) Error() string {
	return fmt.Sprintf("store: transaction control %q must use the transaction API", e.Command)
}

// refuseTransactionControl checks the class reader's first transaction-control command.
func refuseTransactionControl(sql string, result sqlclass.Result) error {
	if result.ControlEnd != 0 {
		return &TransactionControlError{Command: sql[result.ControlStart:result.ControlEnd]}
	}
	return nil
}

// MigrationFunctionClass returns the generated effect of an unqualified migration function name.
func MigrationFunctionClass(name string) Class {
	if _, ok := writingSQLFunctions[name]; ok {
		return Write
	}
	if _, ok := lockingSQLFunctions[name]; ok {
		return Lock
	}
	return Read
}

// WritingSQLFunctions gives the unqualified names of the migrations' writing functions.
func WritingSQLFunctions() []string { return slices.Sorted(maps.Keys(writingSQLFunctions)) }
