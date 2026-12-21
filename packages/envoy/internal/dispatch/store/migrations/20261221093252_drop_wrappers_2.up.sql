-- The keyed policies no longer need the permissive viewer wrappers.
drop function public.dispatch_rule_p(text);
drop function public.dispatch_rule_i(text);
drop function public.dispatch_rule_l(text, text);
drop function public.dispatch_rule_cr(uuid);
drop function public.dispatch_rule_fp();
drop function public.dispatch_rule_projects(text, text);
drop function public.dispatch_rule_word_questions(text);
drop function public.dispatch_rule_write_suggestions(uuid, text, uuid);
