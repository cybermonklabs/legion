package carry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
	"github.com/sjawhar/legion/tools/moves/internal/vcs"
)

func addModuleSourceConflicts(ctx context.Context, co vcs.Checkout, state *transform.ModuleSourceCarry, trees []string, merged gitx.MergeResult, stdout io.Writer) (gitx.MergeResult, []vcs.SourceCompanion, error) {
	if state == nil || len(state.Conflicts) == 0 {
		return merged, nil, nil
	}
	r := co.Repo()
	taken := map[string]bool{}
	for _, tree := range append(trees, merged.Tree) {
		entries, err := r.LsTree(ctx, tree)
		if err != nil {
			return merged, nil, err
		}
		for _, entry := range entries {
			first, _, _ := strings.Cut(entry.Path, "/")
			taken[first] = true
		}
	}
	for _, stage := range merged.Stages {
		first, _, _ := strings.Cut(stage.Path, "/")
		taken[first] = true
	}
	var companions []vcs.SourceCompanion
	var edits []gitx.Edit
	for _, conflict := range state.Conflicts {
		name := ""
		for n := 0; ; n++ {
			candidate := ".legion-carry-source-" + strconv.Itoa(n)
			if taken[candidate] || taken[candidate+".json"] {
				continue
			}
			available := true
			for _, path := range []string{candidate, candidate + ".json"} {
				_, err := os.Lstat(filepath.Join(co.Root(), path))
				if err == nil {
					available = false
					break
				}
				if !errors.Is(err, fs.ErrNotExist) {
					return merged, nil, err
				}
			}
			if available {
				name = candidate
				break
			}
		}
		taken[name], taken[name+".json"] = true, true
		blobs := [3]transform.SourceBlob{conflict.Base, conflict.OwnerNow, conflict.CopyNow}
		var contents [3][]byte
		for i, blob := range blobs {
			if !blob.Present {
				continue
			}
			data, err := r.Blob(ctx, blob.OID)
			if err != nil {
				return merged, nil, err
			}
			contents[i] = data
			merged.Stages = append(merged.Stages, gitx.Stage{Path: name, Number: i + 1, OID: blob.OID, Mode: blob.Mode})
		}
		var rendered strings.Builder
		writeSide := func(marker, label string, data []byte) {
			fmt.Fprintf(&rendered, "%s %s\n", marker, label)
			rendered.Write(data)
			if len(data) > 0 && data[len(data)-1] != '\n' {
				rendered.WriteByte('\n')
			}
		}
		writeSide("<<<<<<<", "input owner "+conflict.Owner, contents[1])
		writeSide("|||||||", "invocation origin source "+conflict.Source, contents[0])
		rendered.WriteString("=======\n")
		rendered.Write(contents[2])
		if len(contents[2]) > 0 && contents[2][len(contents[2])-1] != '\n' {
			rendered.WriteByte('\n')
		}
		fmt.Fprintf(&rendered, ">>>>>>> input competing source %s\n", conflict.Source)
		oid, err := r.HashBlob(ctx, []byte(rendered.String()))
		if err != nil {
			return merged, nil, err
		}
		edits = append(edits, gitx.Edit{Path: name, Mode: "100644", OID: oid})
		metadata, err := json.MarshalIndent(conflict, "", "  ")
		if err != nil {
			return merged, nil, err
		}
		evidence, err := r.HashBlob(ctx, append(metadata, '\n'))
		if err != nil {
			return merged, nil, err
		}
		edits = append(edits, gitx.Edit{Path: name + ".json", Mode: "100644", OID: evidence})
		merged.Conflicted = append(merged.Conflicted, name)
		companions = append(companions, vcs.SourceCompanion{Path: name, Evidence: name + ".json", Owner: conflict.Owner, Source: conflict.Source, Map: conflict.Evidence.MapID})
		_, _ = fmt.Fprintf(stdout, "legion-carry: MODULE SOURCE: map %s: %s preserves %s versus owner %s; %s binds the immutable input and origin. Native stages are 1 origin source, 2 input owner, 3 competing input source; Git index stages are 1 origin source, 2 competing input source, 3 input owner, not upstream.\n", conflict.Evidence.MapID, name, conflict.Source, conflict.Owner, name+".json")
	}
	tree, err := r.EditTree(ctx, merged.Tree, edits)
	if err != nil {
		return merged, nil, err
	}
	merged.Tree, merged.Clean = tree, false
	slices.Sort(merged.Conflicted)
	return merged, companions, nil
}
