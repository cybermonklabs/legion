package contractsource

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/types"
	"strings"
)

const driverPath = "github.com/jackc/pgx/v5"
const driverVersion = "v5.13.0"
const apiVersion = "pgx-v5.13.0-execution-dependencies-v1"

var driverSources = map[string]string{
	"conn.go":              "805cf9a98d46cc85aaa8c6d351d97dc64bed6e75940a9c31d430b4dfc528bac1",
	"batch.go":             "c7fe168b12c8830bf6aa9d26ed0f3c5d09b7b3d428e50623e98621daa2bde2ab",
	"tx.go":                "f4cf975222005d0d625705430b4aceb5a8a15e18c2dd44ecfa1ca57fb7c6b874",
	"copy_from.go":         "ddc26ac0c3afd124b20f448fc2c6b81fa572f57dfb9ad008ff1f5fe01fc4ea86",
	"tracer.go":            "aeccd7f66329c6ff840b6e7b3452bcc7a69ac421e3ddc8491ac11dfe2decb172",
	"named_args.go":        "b0233c4b203c0f7ca5982ed483726f3964f5d039c7dfd4e78ff377b17fa34995",
	"pgconn/pgconn.go":     "72ea275ff836ff6a5a5eebb37df8e6c992d88fcce0dd0130a8b073bf79fd8e97",
	"pgconn/config.go":     "902f3acb60a65b7fa3d11354de1a1dfd0e62800d45979fc8bce188072aebad3e",
	"pgproto3/frontend.go": "be88538ccbd1bf474c62663f1edef686b6f0580401cb48cc93e3fbafd2bb125b",
}

func APIIdentity() string {
	encoded, _ := json.Marshal(struct {
		Version string
		Sources map[string]string
	}{apiVersion, driverSources})
	sum := sha256.Sum256(encoded)
	return apiVersion + ":" + hex.EncodeToString(sum[:])
}

func driverBoundary(program *Program) string {
	present := false
	for name := range program.SourceFiles {
		if strings.HasPrefix(name, "module/"+driverPath+"@") {
			present = true
		}
	}
	if !present {
		return "selected driver is not the supported source revision"
	}
	for file, digest := range driverSources {
		if actual, selected := program.SourceFiles["module/"+driverPath+"@"+driverVersion+"/"+file]; selected && actual != digest {
			return "supported driver source mismatch: " + file
		}
	}
	for _, file := range []string{"pgconn/pgconn.go", "pgconn/config.go"} {
		if program.SourceFiles["module/"+driverPath+"@"+driverVersion+"/"+file] != driverSources[file] {
			return "supported driver source is absent: " + file
		}
	}
	return ""
}

func functionIdentity(fn *types.Func) PrimitiveFunction {
	if fn == nil {
		return PrimitiveFunction{}
	}
	return inventoryFunction(fn)
}

func typeIdentity(typ types.Type) (string, string) {
	if typ == nil {
		return "", ""
	}
	typ = types.Unalias(typ)
	if pointer, ok := typ.(*types.Pointer); ok {
		typ = types.Unalias(pointer.Elem())
	}
	if named, ok := typ.(*types.Named); ok && named.Obj().Pkg() != nil {
		return named.Obj().Pkg().Path(), named.Obj().Name()
	}
	return "", ""
}

func apiPackage(pkg string) bool { return pkg == driverPath || strings.HasPrefix(pkg, driverPath+"/") }

func unsupportedAPI(id PrimitiveFunction) string {
	return fmt.Sprintf("SQL-relevant driver state is unresolved at %s.%s (%s)", id.Package, id.Name, id.Receiver)
}
