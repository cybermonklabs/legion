-- 20261229070030_people_hold grants the read role its six columns of people, but the read role's
-- cutover (20261224052013) ends every earlier grant, so a database that runs that migration before
-- the cutover loses them. The grant follows the cutover here.
-- "Before the cutover" means applied out of numeric order: by number, the cutover comes first.
grant select (confirm_tried_at, held_earlier_sub, held_since, hosted_domain, outliving_checked_at,
  signed_out_at) on public.people to dispatch_reader;
