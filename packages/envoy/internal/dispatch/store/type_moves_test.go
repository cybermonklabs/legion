package store

type typeMove struct {
	name                              string
	create, parameter, between, value string
	replaces                          bool
	catalogReplaces                   bool
}

var typeMoves = []typeMove{
	{name: "a composite type renamed and made again, then a harmless overload of the new one",
		create: "create type %s as (a integer)", parameter: "%s",
		between: "alter type %[1]s rename to %[1]s_old;\ncreate type %[1]s as (a integer)", value: "%[1]s_old"},
	{name: "a composite type of another name renamed and made again, then a harmless redefinition", replaces: true,
		create: "create type %s as (a integer)", parameter: "%s",
		between: "alter type %[2]s rename to %[2]s_old;\ncreate type %[2]s as (a integer)", value: "%[1]s"},
	{name: "a table's row type renamed and made again, then a harmless overload of the new one",
		create: "create table %s (a integer)", parameter: "%s",
		between: "alter table %[1]s rename to %[1]s_old;\ncreate table %[1]s (a integer)", value: "%[1]s_old"},
	{name: "a table's row type of another name renamed and made again, then a harmless redefinition", replaces: true,
		create: "create table %s (a integer)", parameter: "%s",
		between: "alter table %[2]s rename to %[2]s_old;\ncreate table %[2]s (a integer)", value: "%[1]s"},
	{name: "a domain renamed and made again, then a harmless overload of the new one",
		create: "create domain %s as integer", parameter: "%s",
		between: "alter domain %[1]s rename to %[1]s_old;\ncreate domain %[1]s as integer", value: "%[1]s_old"},
	{name: "a domain of another name renamed and made again, then a harmless redefinition", replaces: true,
		create: "create domain %s as integer", parameter: "%s",
		between: "alter domain %[2]s rename to %[2]s_old;\ncreate domain %[2]s as integer", value: "%[1]s"},
	{name: "a constraint added to the domain, then a harmless redefinition", replaces: true,
		create: "create domain %s as integer", parameter: "%s",
		between: "alter domain %[1]s add constraint %[1]s_positive check (value > 0)", value: "%[1]s"},
	{name: "the array type of a composite type renamed and made again, then a harmless overload of the new one",
		create: "create type %s as (a integer)", parameter: "%s[]",
		between: "alter type %[1]s rename to %[1]s_old;\ncreate type %[1]s as (a integer)", value: "%[1]s_old[]"},
	{name: "the array type of a composite type of another name renamed and made again, then a harmless redefinition", replaces: true,
		create: "create type %s as (a integer)", parameter: "%s[]",
		between: "alter type %[2]s rename to %[2]s_old;\ncreate type %[2]s as (a integer)", value: "%[1]s[]"},
	{name: "the array type PostgreSQL names with a suffix, where a type holds its underscore name, of a composite type renamed and made again, then a harmless overload of the new one",
		create: "create type _%[1]s as (a integer);\ncreate type %[1]s as (a integer)", parameter: "_%s_1",
		between: "alter type %[1]s rename to %[1]s_old;\ncreate type %[1]s as (a integer)", value: "%[1]s_old[]"},
	{name: "the array type, spelled with brackets, of a composite type whose underscore name a type holds, renamed and made again, then a harmless overload of the new one",
		create: "create type _%[1]s as (a integer);\ncreate type %[1]s as (a integer)", parameter: "%s[]",
		between: "alter type %[1]s rename to %[1]s_old;\ncreate type %[1]s as (a integer)", value: "%[1]s_old[]"},
	{name: "the array type PostgreSQL names with a suffix, beside a type of another name renamed and made again, then a harmless redefinition, which could define another overload", catalogReplaces: true,
		create: "create type _%[1]s as (a integer);\ncreate type %[1]s as (a integer)", parameter: "_%s_1",
		between: "alter type %[2]s rename to %[2]s_old;\ncreate type %[2]s as (a integer)", value: "%[1]s[]"},
	{name: "an underscore-named composite type renamed and made again, then a harmless overload of the new one",
		create: "create type _%s as (a integer)", parameter: "_%s",
		between: "alter type _%[1]s rename to _%[1]s_old;\ncreate type _%[1]s as (a integer)", value: "_%[1]s_old"},
	{name: "an underscore-named composite type, beside one of another name renamed and made again, then a harmless redefinition, which could define another overload", catalogReplaces: true,
		create: "create type _%s as (a integer)", parameter: "_%s",
		between: "alter type _%[2]s rename to _%[2]s_old;\ncreate type _%[2]s as (a integer)", value: "_%[1]s"},
	{name: "an underscore-named composite type redefined harmlessly with no move between", replaces: true,
		create: "create type _%s as (a integer)", parameter: "_%s", value: "_%[1]s"},
}
