set local lock_timeout = '500ms';
lock table "public"."ci_lane_covers",
  "public"."ci_receipt_debts"
  in access exclusive mode nowait;
drop policy dispatch_other_roles on "public"."ci_lane_covers";
drop policy dispatch_row_security on "public"."ci_lane_covers";
alter table only "public"."ci_lane_covers" disable row level security;
grant select, insert, update, delete on "public"."ci_lane_covers" to dispatch_app;
drop policy dispatch_other_roles on "public"."ci_receipt_debts";
drop policy dispatch_row_security on "public"."ci_receipt_debts";
alter table only "public"."ci_receipt_debts" disable row level security;
grant select, insert, update, delete on "public"."ci_receipt_debts" to dispatch_app;
