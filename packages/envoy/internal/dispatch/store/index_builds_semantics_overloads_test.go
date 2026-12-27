package store

import (
	"slices"
	"strings"
	"testing"
)

func TestGuardFloatPrecisionKeepsCatalogOverloadsApart(t *testing.T) {
	t.Parallel()
	const (
		harmless = " returns void language plpgsql as $k$ begin perform 1; end $k$"
		building = " returns void language plpgsql as $k$ begin create index if not exists things_k on things (n); end $k$"
	)
	rig := newGuardRig(t)
	for _, row := range []struct {
		name, catalog, call string
		pending             []string
		replaced            bool
	}{
		{name: "hexadecimal_24_beside_double_precision", catalog: "double precision", pending: []string{"float(0x18)"}, call: "double precision"},
		{name: "hexadecimal_24_replaces_real", catalog: "real", pending: []string{"float(0x18)"}, call: "real", replaced: true},
		{name: "separated_24_beside_double_precision", catalog: "double precision", pending: []string{"float(2_4)"}, call: "double precision"},
		{name: "separated_24_replaces_real", catalog: "real", pending: []string{"float(2_4)"}, call: "real", replaced: true},
		{name: "binary_25_beside_real", catalog: "real", pending: []string{"float(0b11001)"}, call: "real"},
		{name: "octal_25_replaces_double_precision", catalog: "double precision", pending: []string{"float(0o31)"}, call: "double precision", replaced: true},
		{name: "real_then_hexadecimal_24_beside_double_precision", catalog: "double precision", pending: []string{"real", "float(0x18)"}, call: "double precision"},
		{name: "hexadecimal_24_then_real_beside_double_precision", catalog: "double precision", pending: []string{"float(0x18)", "real"}, call: "double precision"},
	} {
		for _, bound := range []struct {
			name  string
			bound guardBound
		}{{"default_bound", guardDefault}, {"above_the_bound", guardEveryTable}} {
			t.Run(row.name+"/"+bound.name, func(t *testing.T) {
				var definitions []string
				for _, typ := range row.pending {
					definitions = append(definitions, "create or replace function ib_k("+typ+")"+harmless)
				}
				input := guardRow{before: []string{"create function ib_k(" + row.catalog + ")" + harmless},
					direct:  []string{"create or replace function ib_k(" + row.catalog + ")" + building},
					pending: []string{strings.Join(definitions, ";\n"), "select ib_k(1::" + row.call + ")"}, bound: bound.bound}
				if !row.replaced {
					input.refused = []string{guardBeforeMerge + fixCalledBody}
				}
				outcome := rig.run(t, input)
				outcome.check(t, input)
				ctx := t.Context()
				read := func() (overloads []string, built bool) {
					t.Helper()
					if err := outcome.store.Pool.QueryRow(ctx, `select
						coalesce(array_agg(format_type(p.proargtypes[0], null) order by format_type(p.proargtypes[0], null)), '{}'),
						to_regclass('public.things_k') is not null
						from pg_proc p where p.pronamespace = 'public'::regnamespace and p.proname = 'ib_k' and p.pronargs = 1`).Scan(&overloads, &built); err != nil {
						t.Fatal(err)
					}
					return overloads, built
				}
				if row.replaced {
					if overloads, built := read(); !slices.Equal(overloads, []string{row.catalog}) || built {
						t.Errorf("the applied replacement left overloads %q and a built things_k=%t; want [%s] and none", overloads, built, row.catalog)
					}
					return
				}
				if overloads, built := read(); !slices.Equal(overloads, []string{row.catalog}) || built {
					t.Fatalf("the refused run left overloads %q and a built things_k=%t; want [%s] and none", overloads, built, row.catalog)
				}
				if _, err := outcome.store.Pool.Exec(ctx, input.pending[0]); err != nil {
					t.Fatalf("define the pending overloads outside the runner: %v", err)
				}
				if _, err := outcome.store.Pool.Exec(ctx, input.pending[1]); err != nil {
					t.Fatalf("call the catalog's overload outside the runner: %v", err)
				}
				if overloads, built := read(); !slices.Equal(overloads, []string{"double precision", "real"}) || !built {
					t.Errorf("outside the runner the definitions left overloads %q and a built things_k=%t; want [double precision real] and the catalog body's build", overloads, built)
				}
			})
		}
	}
}
