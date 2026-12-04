package pgmigrate

import (
	"context"
	"strings"
	"testing"
)

// A sequence creates no row type. Its relation name can still change what a later statement
// resolves to, so a collision turns off the catalog reads the census uses to admit addColumn.
func TestCensusKeepsLaterExemptionsAfterCreateSequence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := catalogOnlyDatabase(t, ctx, 1)
	const sequence = "create sequence new_seq;"
	const readSequence = "select last_value from new_seq;"
	longName := strings.Repeat("a", 62)
	for _, row := range []struct {
		name       string
		migrations []string
		exemptions []string
		refused    int // one-based migration position; zero when none is refused
		reason     string
	}{
		{
			name:       "sequence then add column",
			migrations: []string{sequence, addColumn},
			exemptions: []string{"create sequence", "alter table"},
		},
		{
			name:       "sequence and add column together",
			migrations: []string{paired(sequence)},
			exemptions: []string{"create sequence and alter table"},
		},
		{
			name:       "if not exists",
			migrations: []string{"create sequence if not exists new_seq;", addColumn},
			exemptions: []string{"create sequence", "alter table"},
		},
		{
			name:       "collision in the same migration",
			migrations: []string{sequence + " " + readSequence, addColumn},
			exemptions: []string{"", ""},
			refused:    2,
		},
		{
			name:       "collision in a later migration",
			migrations: []string{sequence, readSequence, addColumn},
			exemptions: []string{"create sequence", "", ""},
			refused:    3,
		},
		{
			name:       "collision before an add column in the same migration",
			migrations: []string{paired(sequence + " create view v_seq as " + readSequence)},
			exemptions: []string{""},
			refused:    1,
		},
		{
			name:       "qualified collision after clipping a multibyte identifier",
			migrations: []string{`create sequence early."` + longName + `éx";`, `select last_value from public."` + longName + `üy";`, addColumn},
			exemptions: []string{"create sequence", "", ""},
			refused:    3,
		},
		{
			name:       "another relation and a string literal",
			migrations: []string{sequence, "select count(*) from big2; select nextval('new_seq');", addColumn},
			exemptions: []string{"create sequence", "", "alter table"},
		},
		{
			name:       "same name only before the sequence",
			migrations: []string{readSequence, sequence, addColumn},
			exemptions: []string{"", "create sequence", "alter table"},
		},
		{
			name:       "quoted name with different case",
			migrations: []string{`create sequence "New_Seq";`, readSequence, addColumn},
			exemptions: []string{"create sequence", "", "alter table"},
		},
		{
			name:       "owned by an existing table before add column",
			migrations: []string{"create sequence new_seq owned by big.id;", addColumn},
			exemptions: []string{"", ""},
			refused:    2,
		},
		{
			name:       "owned by takes an exemption that needs no catalog read",
			migrations: []string{"create sequence new_seq owned by big.id;", "alter table big alter column flag drop default;"},
			exemptions: []string{"", ""},
			refused:    2,
			reason:     "holds a statement that is off the list of statements that keep the catalog reads on",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			for i, entry := range censusOf(t, ctx, conn, row.migrations) {
				if want := row.exemptions[i]; entry.TableSizeExemption != want {
					t.Errorf("%s: exemption %q, refusals %q; want exemption %q", entry.Migration.Name, entry.TableSizeExemption, entry.Refusals, want)
				}
				if i+1 == row.refused {
					if !refusalSays(entry, aboveTheLimit, row.reason) {
						t.Errorf("%s: exemption %q, refusals %q; want a size refusal containing %q", entry.Migration.Name, entry.TableSizeExemption, entry.Refusals, row.reason)
					}
				} else if len(entry.Refusals) != 0 {
					t.Errorf("%s: refusals %q; want no refusal", entry.Migration.Name, entry.Refusals)
				}
			}
		})
	}
}

func TestTableSizeExemptionDetectsASequenceCollisionWithoutCensusReadAhead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := catalogOnlyDatabase(t, ctx, 1)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	classified, err := tableSizeExemption(ctx, tx, tx, "create sequence new_seq; create view v_seq as select last_value from new_seq; "+addColumn)
	if err != nil {
		t.Fatal(err)
	}
	if classified.exemption != "" || !classified.readsOff || !classified.laterReadsOff {
		t.Fatalf("classified = %+v; want no exemption and readsOff/laterReadsOff true", classified)
	}
}
