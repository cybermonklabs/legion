-- 20270102081213_ci_repair_needs_reads_item_commits.up.sql: the view reads the replaced commits from pull_request_item_heads.
--
-- It stands alone, because a new text stops the reads of the view. A new text also resets the options of a view.

set local lock_timeout = '1s';
create or replace view public.ci_repair_needs with (security_invoker = on) as
 WITH askable AS NOT MATERIALIZED (
         SELECT lower(h.repo) AS repo,
            h.head_sha
           FROM pull_request_heads h
          WHERE h.state = 'open'::text OR h.state = 'merged'::text AND COALESCE(h.merged_at, h.event_at) > (now() - '30 days'::interval)
        UNION
         SELECT i.repo,
            i.head_sha
           FROM pull_request_item_heads i
             JOIN pull_request_heads h ON lower(h.repo) = i.repo AND h.number = i.number AND h.state = 'open'::text
          WHERE i.left_at IS NOT NULL
        ), quiet_heads AS NOT MATERIALIZED (
         SELECT q.repo,
            q.head_sha
           FROM ( SELECT lower(h.repo) AS repo,
                    h.head_sha
                   FROM pull_request_heads h
                  WHERE h.state = 'open'::text OR h.state = 'merged'::text AND COALESCE(h.merged_at, h.event_at) > (now() - '30 days'::interval)
                UNION
                 SELECT lower(w.repo) AS lower,
                    w.head_sha
                   FROM ci_workflow_runs w
                  WHERE (w.event = 'merge_group'::text OR w.on_default_branch) AND (w.event = 'merge_group'::text OR w.event = 'push'::text) AND w.first_stored_at > (now() - '30 days'::interval) AND NOT w.stub) q
          WHERE NOT (EXISTS ( SELECT 1
                   FROM pull_request_item_heads i
                     JOIN pull_request_heads h ON lower(h.repo) = i.repo AND h.number = i.number AND h.state = 'open'::text
                  WHERE i.repo = q.repo AND i.head_sha = q.head_sha AND i.left_at IS NOT NULL))
        ), held_runs AS NOT MATERIALIZED (
         SELECT r.check_run_id,
            r.repository_id,
            r.repo,
            r.head_sha,
            r.name,
            r.app_id,
            r.app_slug,
            r.check_suite_id,
            r.status,
            r.conclusion,
            r.started_at,
            r.completed_at,
            r.html_url,
            r.output_title,
            r.output_summary,
            r.unresolved,
            r.unresolved_at,
            r.body_omitted,
            r.gone,
            r.first_stored_at,
            r.first_delivery_at,
            r.last_delivery_at,
            r.last_message_at,
            r.read_at,
            r.read_status,
            r.read_phase,
            r.read_boundary,
            r.read_boundary_epoch,
            r.read_boundary_at,
            r.stream_seq,
            r.stream_epoch,
            r.delivery,
            r.listed_attempt,
            r.stub
           FROM askable a
             JOIN ci_check_runs r ON lower(r.repo) = a.repo AND r.head_sha = a.head_sha
        ), need1 AS (
         SELECT 'check_run'::text AS kind,
            r.check_run_id AS object_id,
            ''::text AS object_name,
            r.repo,
            r.head_sha,
            r.check_suite_id AS suite_id,
            0 AS attempt,
            1 AS need,
            p.origin,
            r.read_at,
            r.read_status,
            r.gone,
            COALESCE(r.app_id, 0::bigint) = ANY (ARRAY[0::bigint, 15368::bigint]) AS can_hold,
            1 AS requests
           FROM held_runs r
             CROSS JOIN LATERAL ( SELECT min(proof.at) AS origin
                   FROM ( SELECT COALESCE(GREATEST(s.last_delivery_at, s.ok_read_at), s.first_stored_at) AS at
                           FROM ci_check_suites s
                          WHERE s.check_suite_id = r.check_suite_id AND NOT s.stub AND s.status = 'completed'::text AND ci_suite_current(s.check_suite_id, s.updated_at, s.completed_attempt)
                        UNION ALL
                         SELECT COALESCE(GREATEST(w.last_delivery_at, w.ok_read_at), w.first_stored_at) AS "coalesce"
                           FROM ci_workflow_runs w
                          WHERE w.check_suite_id = r.check_suite_id AND NOT w.stub AND w.status = 'completed'::text AND w.run_attempt = ci_suite_newest_attempt(r.check_suite_id)) proof
                  WHERE proof.at > COALESCE(r.first_delivery_at, r.first_stored_at)) p
          WHERE NOT r.stub AND r.status <> 'completed'::text AND p.origin IS NOT NULL
        ), named_suites AS NOT MATERIALIZED (
         SELECT DISTINCT ON (r.repo, r.head_sha, r.check_suite_id) r.check_suite_id AS suite_id,
            r.repo,
            r.head_sha,
            COALESCE(r.first_delivery_at, r.first_stored_at) AS named_at
           FROM held_runs r
          WHERE NOT r.stub AND r.app_id = 15368 AND r.check_suite_id <> 0
          ORDER BY r.repo, r.head_sha, r.check_suite_id, (COALESCE(r.first_delivery_at, r.first_stored_at))
        ), need2 AS (
         SELECT 'check_suite'::text AS text,
            n_1.suite_id,
            ''::text AS text,
            n_1.repo,
            n_1.head_sha,
            n_1.suite_id,
            0 AS "?column?",
            2 AS "?column?",
            COALESCE(GREATEST(w.last_delivery_at, w.ok_read_at), w.first_stored_at) AS "coalesce",
            s.read_at,
            s.read_status,
            COALESCE(s.gone, false) AS "coalesce",
            true AS "?column?",
            1 AS "?column?"
           FROM named_suites n_1
             LEFT JOIN ci_check_suites s ON s.check_suite_id = n_1.suite_id
             JOIN ci_workflow_runs w ON w.check_suite_id = n_1.suite_id AND NOT w.stub AND w.status = 'completed'::text AND w.run_attempt = ci_suite_newest_attempt(n_1.suite_id)
          WHERE s.check_suite_id IS NULL OR s.stub OR s.status <> 'completed'::text OR NOT ci_suite_current(s.check_suite_id, s.updated_at, s.completed_attempt)
        ), held_suites AS NOT MATERIALIZED (
         SELECT s.check_suite_id,
            s.repository_id,
            s.repo,
            s.head_sha,
            s.app_id,
            s.app_slug,
            s.status,
            s.conclusion,
            s.head_branch,
            s.latest_check_runs_count,
            s.lists_pull_request,
            s.updated_at,
            s.completed_attempt,
            s.body_omitted,
            s.gone,
            s.first_stored_at,
            s.first_delivery_at,
            s.last_delivery_at,
            s.last_message_at,
            s.read_at,
            s.read_status,
            s.read_phase,
            s.stream_seq,
            s.stream_epoch,
            s.delivery,
            s.stub,
            s.ok_read_at
           FROM askable a
             JOIN ci_check_suites s ON lower(s.repo) = a.repo AND s.head_sha = a.head_sha
          WHERE NOT s.stub
        ), need3 AS (
         SELECT 'suite_runs'::text AS text,
            s.check_suite_id,
            ''::text AS text,
            s.repo,
            s.head_sha,
            s.check_suite_id,
            GREATEST(ci_suite_newest_attempt(s.check_suite_id), 1) AS "greatest",
            3 AS "?column?",
            COALESCE(GREATEST(s.last_delivery_at, s.ok_read_at), s.first_stored_at) AS "coalesce",
            listing.read_at,
            listing.read_status,
            s.gone,
            COALESCE(s.app_id, 0::bigint) = ANY (ARRAY[0::bigint, 15368::bigint]) AS "?column?",
            GREATEST(1, (s.latest_check_runs_count + 99) / 100) AS "greatest"
           FROM held_suites s
             CROSS JOIN LATERAL ( SELECT read.read_at,
                    read.read_status
                   FROM ( SELECT s.read_at,
                            s.read_status
                        UNION ALL
                         SELECT r.read_at,
                            r.read_status
                           FROM ci_check_runs r
                          WHERE r.check_suite_id = s.check_suite_id AND NOT r.stub AND r.listed_attempt IS NOT NULL) read
                  ORDER BY read.read_at DESC NULLS LAST
                 LIMIT 1) listing
          WHERE s.status = 'completed'::text AND ci_suite_current(s.check_suite_id, s.updated_at, s.completed_attempt) AND ci_suite_short(s.check_suite_id, s.latest_check_runs_count)
        ), need4 AS (
         SELECT 'check_run'::text AS text,
            r.check_run_id,
            ''::text AS text,
            r.repo,
            r.head_sha,
            r.check_suite_id,
            0 AS "?column?",
            4 AS "?column?",
            r.unresolved_at,
            r.read_at,
            r.read_status,
            r.gone,
            COALESCE(r.app_id, 0::bigint) = ANY (ARRAY[0::bigint, 15368::bigint]) AS "?column?",
            1 AS "?column?"
           FROM held_runs r
          WHERE NOT r.stub AND r.unresolved AND r.unresolved_at IS NOT NULL
        ), need5 AS (
         SELECT 'check_run'::text AS text,
            r.check_run_id,
            ''::text AS text,
            r.repo,
            r.head_sha,
            COALESCE(r.check_suite_id, 0::bigint) AS "coalesce",
            0 AS "?column?",
            5 AS "?column?",
            COALESCE(r.last_delivery_at, r.first_stored_at) AS "coalesce",
            r.read_at,
            r.read_status,
            r.gone,
            COALESCE(r.app_id, 0::bigint) = ANY (ARRAY[0::bigint, 15368::bigint]) AS "?column?",
            1 AS "?column?"
           FROM held_runs r
          WHERE NOT r.stub AND r.body_omitted
        UNION ALL
         SELECT 'check_suite'::text AS text,
            s.check_suite_id,
            ''::text AS text,
            s.repo,
            s.head_sha,
            s.check_suite_id,
            0,
            5,
            COALESCE(s.last_delivery_at, s.first_stored_at) AS "coalesce",
            s.read_at,
            s.read_status,
            s.gone,
            COALESCE(s.app_id, 0::bigint) = ANY (ARRAY[0::bigint, 15368::bigint]),
            1
           FROM held_suites s
          WHERE s.body_omitted
        UNION ALL
         SELECT 'status'::text AS text,
            0::bigint AS int8,
            c.context,
            c.repo,
            c.head_sha,
            0::bigint AS int8,
            0,
            5,
            COALESCE(c.last_delivery_at, c.first_stored_at) AS "coalesce",
            c.read_at,
            c.read_status,
            false,
            false,
            1
           FROM askable a
             JOIN ci_commit_statuses c ON lower(c.repo) = a.repo AND c.head_sha = a.head_sha
          WHERE c.body_omitted
        ), need6 AS (
         SELECT 'check_run'::text AS text,
            j.job_id,
            ''::text AS text,
            j.repo,
            j.head_sha,
            COALESCE(( SELECT w.check_suite_id
                   FROM ci_workflow_runs w
                  WHERE w.run_id = j.run_id AND w.run_attempt = j.run_attempt AND NOT w.stub), 0::bigint) AS "coalesce",
            0 AS "?column?",
            6 AS "?column?",
            COALESCE(j.last_delivery_at, j.first_stored_at) AS "coalesce",
            r.read_at,
            r.read_status,
            COALESCE(r.gone, false) AS "coalesce",
            true AS "?column?",
            1 AS "?column?"
           FROM askable a
             JOIN ci_workflow_jobs j ON lower(j.repo) = a.repo AND j.head_sha = a.head_sha
             LEFT JOIN ci_check_runs r ON r.check_run_id = j.job_id
          WHERE j.status = 'completed'::text AND (r.check_run_id IS NULL OR r.stub OR r.status <> 'completed'::text)
        ), held_attempts AS NOT MATERIALIZED (
         SELECT w.run_id,
            w.run_attempt,
            w.check_suite_id,
            w.repo,
            w.head_sha,
            w.path,
            w.event,
            w.head_branch,
            w.on_default_branch,
            w.status,
            w.conclusion,
            w.run_started_at,
            w.updated_at,
            w.first_stored_at,
            w.first_delivery_at,
            w.last_delivery_at,
            w.last_message_at,
            w.read_at,
            w.read_status,
            w.read_phase,
            w.stream_seq,
            w.stream_epoch,
            w.delivery,
            w.stub,
            w.gone,
            w.ok_read_at
           FROM askable a
             JOIN ci_workflow_runs w ON lower(w.repo) = a.repo AND w.head_sha = a.head_sha
          WHERE NOT w.stub
        ), need7 AS (
         SELECT 'workflow_run'::text AS text,
            newest.run_id,
            ''::text AS text,
            newest.repo,
            newest.head_sha,
            COALESCE(above.check_suite_id, 0::bigint) AS "coalesce",
            k.attempt,
            7 AS "?column?",
            above.at,
            stub.read_at,
            stub.read_status,
            COALESCE(stub.gone, false) AS "coalesce",
            true AS "?column?",
            1 AS "?column?"
           FROM ( SELECT DISTINCT ON (w.repo, w.head_sha, w.run_id) w.run_id,
                    w.repo,
                    w.head_sha,
                    w.run_attempt
                   FROM held_attempts w
                  ORDER BY w.repo, w.head_sha, w.run_id, w.run_attempt DESC) newest
             CROSS JOIN LATERAL generate_series(GREATEST(1, newest.run_attempt - 99), newest.run_attempt - 1) k(attempt)
             CROSS JOIN LATERAL ( SELECT w.check_suite_id,
                    COALESCE(w.first_delivery_at, w.first_stored_at) AS at
                   FROM ci_workflow_runs w
                  WHERE w.run_id = newest.run_id AND w.run_attempt > k.attempt AND NOT w.stub
                  ORDER BY w.run_attempt
                 LIMIT 1) above
             LEFT JOIN ci_workflow_runs stub ON stub.run_id = newest.run_id AND stub.run_attempt = k.attempt
          WHERE stub.run_id IS NULL OR stub.stub
        ), need8 AS (
         SELECT 'workflow_run'::text AS text,
            n_1.run_id,
            ''::text AS text,
            s.repo,
            s.head_sha,
            s.check_suite_id,
            0 AS "?column?",
            8 AS "?column?",
            COALESCE(GREATEST(s.last_delivery_at, s.ok_read_at), s.first_stored_at) AS "coalesce",
            stub.read_at,
            stub.read_status,
            COALESCE(stub.gone, false) AS "coalesce",
            true AS "?column?",
            1 AS "?column?"
           FROM held_suites s
             CROSS JOIN LATERAL ( SELECT "substring"(r.html_url, '/actions/runs/([0-9]+)'::text)::bigint AS run_id
                   FROM ci_check_runs r
                  WHERE r.check_suite_id = s.check_suite_id AND NOT r.stub AND r.html_url ~ '/actions/runs/[0-9]+'::text
                  ORDER BY r.check_run_id
                 LIMIT 1) n_1
             LEFT JOIN ci_workflow_runs stub ON stub.run_id = n_1.run_id AND stub.run_attempt = 0 AND stub.stub
          WHERE s.app_id = 15368 AND s.status = 'completed'::text AND NOT (EXISTS ( SELECT 1
                   FROM ci_workflow_runs w
                  WHERE w.check_suite_id = s.check_suite_id AND NOT w.stub))
        ), need9 AS (
         SELECT 'check_run'::text AS text,
            r.check_run_id,
            ''::text AS text,
            r.repo,
            r.head_sha,
            r.check_suite_id,
            0 AS "?column?",
            9 AS "?column?",
            COALESCE(r.last_delivery_at, r.first_delivery_at, r.first_stored_at) AS "coalesce",
            r.read_at,
            r.read_status,
            r.gone,
            COALESCE(r.app_id, 0::bigint) = ANY (ARRAY[0::bigint, 15368::bigint]) AS "?column?",
            1 AS "?column?"
           FROM quiet_heads q
             JOIN ci_check_runs r ON lower(r.repo) = q.repo AND r.head_sha = q.head_sha
          WHERE NOT r.stub AND r.status <> 'completed'::text AND NOT (r.app_id = 15368 AND ((EXISTS ( SELECT 1
                   FROM ci_workflow_runs w
                  WHERE w.check_suite_id = r.check_suite_id AND NOT w.stub AND w.status <> 'completed'::text)) OR (EXISTS ( SELECT 1
                   FROM ci_workflow_jobs j
                  WHERE j.job_id = r.check_run_id AND j.status <> 'completed'::text))))
        UNION ALL
         SELECT 'workflow_run'::text AS text,
            w.run_id,
            ''::text AS text,
            w.repo,
            w.head_sha,
            w.check_suite_id,
            w.run_attempt,
            9,
            COALESCE(w.last_delivery_at, w.first_delivery_at, w.first_stored_at) AS "coalesce",
            w.read_at,
            w.read_status,
            w.gone,
            true,
            1
           FROM quiet_heads q
             JOIN ci_workflow_runs w ON lower(w.repo) = q.repo AND w.head_sha = q.head_sha
          WHERE NOT w.stub AND w.status <> 'completed'::text
        UNION ALL
         SELECT 'check_suite'::text AS text,
            n_1.suite_id,
            ''::text AS text,
            n_1.repo,
            n_1.head_sha,
            n_1.suite_id,
            0,
            9,
            COALESCE(s.last_delivery_at, n_1.named_at) AS "coalesce",
            s.read_at,
            s.read_status,
            COALESCE(s.gone, false) AS "coalesce",
            true,
            1
           FROM ( SELECT DISTINCT ON (r.repo, r.head_sha, r.check_suite_id) r.check_suite_id AS suite_id,
                    r.repo,
                    r.head_sha,
                    COALESCE(r.first_delivery_at, r.first_stored_at) AS named_at
                   FROM quiet_heads q
                     JOIN ci_check_runs r ON lower(r.repo) = q.repo AND r.head_sha = q.head_sha
                  WHERE NOT r.stub AND r.app_id = 15368 AND r.check_suite_id <> 0
                  ORDER BY r.repo, r.head_sha, r.check_suite_id, (COALESCE(r.first_delivery_at, r.first_stored_at))) n_1
             LEFT JOIN ci_check_suites s ON s.check_suite_id = n_1.suite_id
          WHERE s.check_suite_id IS NULL OR s.stub
        ), need10 AS (
         SELECT 'workflow_run'::text AS text,
            w.run_id,
            ''::text AS text,
            w.repo,
            w.head_sha,
            s.check_suite_id,
            w.run_attempt,
            10 AS "?column?",
            COALESCE(GREATEST(s.last_delivery_at, s.ok_read_at), s.first_stored_at) AS "coalesce",
            w.read_at,
            w.read_status,
            w.gone,
            COALESCE(s.app_id, 0::bigint) = ANY (ARRAY[0::bigint, 15368::bigint]) AS "?column?",
            1 AS "?column?"
           FROM ci_workflow_runs w
             JOIN ci_check_suites s ON s.check_suite_id = w.check_suite_id AND NOT s.stub
          WHERE NOT w.stub AND w.status <> 'completed'::text AND s.status = 'completed'::text AND s.completed_attempt = w.run_attempt AND w.run_attempt = ci_suite_newest_attempt(s.check_suite_id) AND ci_suite_current(s.check_suite_id, s.updated_at, s.completed_attempt)
        ), need12 AS (
         SELECT 'status'::text AS text,
            0::bigint AS int8,
            c.context,
            c.repo,
            c.head_sha,
            0::bigint AS int8,
            0 AS "?column?",
            12 AS "?column?",
            GREATEST(gap.gap_to, gap.reads_started_at) AS "greatest",
            c.read_at,
            c.read_status,
            false AS "?column?",
            false AS "?column?",
            1 AS "?column?"
           FROM ( SELECT g.gap_to,
                    g.reads_started_at
                   FROM ci_event_gaps g
                  ORDER BY g.gap_to DESC, g.id DESC
                 LIMIT 1) gap
             CROSS JOIN ( SELECT DISTINCT lower(h.repo) AS repo,
                    h.head_sha
                   FROM pull_request_heads h
                  WHERE h.state = 'open'::text) o
             JOIN ci_commit_statuses c ON lower(c.repo) = o.repo AND c.head_sha = o.head_sha
          WHERE c.state IS NOT NULL AND COALESCE(ci_status_proved_at(c.newer_at, c.status_read_at, true) < gap.gap_to, true) AND NOT (EXISTS ( SELECT 1
                   FROM ci_receipt_uncovered u
                  WHERE u.repo = lower(c.repo) AND u.head_sha = c.head_sha AND u.kind = 'status'::text AND u.context = c.context))
        ), needs(kind, object_id, object_name, repo, head_sha, suite_id, attempt, need, origin, read_at, read_status, gone, can_hold, requests) AS (
         SELECT need1.kind,
            need1.object_id,
            need1.object_name,
            need1.repo,
            need1.head_sha,
            need1.suite_id,
            need1.attempt,
            need1.need,
            need1.origin,
            need1.read_at,
            need1.read_status,
            need1.gone,
            need1.can_hold,
            need1.requests
           FROM need1
        UNION ALL
         SELECT need2.text,
            need2.suite_id,
            need2.text_1 AS text,
            need2.repo,
            need2.head_sha,
            need2.suite_id_1 AS suite_id,
            need2."?column?",
            need2."?column?_1" AS "?column?",
            need2."coalesce",
            need2.read_at,
            need2.read_status,
            need2.coalesce_1 AS "coalesce",
            need2."?column?_2" AS "?column?",
            need2."?column?_3" AS "?column?"
           FROM need2 need2(text, suite_id, text_1, repo, head_sha, suite_id_1, "?column?", "?column?_1", "coalesce", read_at, read_status, coalesce_1, "?column?_2", "?column?_3")
        UNION ALL
         SELECT need3.text,
            need3.check_suite_id,
            need3.text_1 AS text,
            need3.repo,
            need3.head_sha,
            need3.check_suite_id_1 AS check_suite_id,
            need3."greatest",
            need3."?column?",
            need3."coalesce",
            need3.read_at,
            need3.read_status,
            need3.gone,
            need3."?column?_1" AS "?column?",
            need3.greatest_1 AS "greatest"
           FROM need3 need3(text, check_suite_id, text_1, repo, head_sha, check_suite_id_1, "greatest", "?column?", "coalesce", read_at, read_status, gone, "?column?_1", greatest_1)
        UNION ALL
         SELECT need4.text,
            need4.check_run_id,
            need4.text_1 AS text,
            need4.repo,
            need4.head_sha,
            need4.check_suite_id,
            need4."?column?",
            need4."?column?_1" AS "?column?",
            need4.unresolved_at,
            need4.read_at,
            need4.read_status,
            need4.gone,
            need4."?column?_2" AS "?column?",
            need4."?column?_3" AS "?column?"
           FROM need4 need4(text, check_run_id, text_1, repo, head_sha, check_suite_id, "?column?", "?column?_1", unresolved_at, read_at, read_status, gone, "?column?_2", "?column?_3")
        UNION ALL
         SELECT need5.text,
            need5.check_run_id,
            need5.text_1 AS text,
            need5.repo,
            need5.head_sha,
            need5."coalesce",
            need5."?column?",
            need5."?column?_1" AS "?column?",
            need5.coalesce_1 AS "coalesce",
            need5.read_at,
            need5.read_status,
            need5.gone,
            need5."?column?_2" AS "?column?",
            need5."?column?_3" AS "?column?"
           FROM need5 need5(text, check_run_id, text_1, repo, head_sha, "coalesce", "?column?", "?column?_1", coalesce_1, read_at, read_status, gone, "?column?_2", "?column?_3")
        UNION ALL
         SELECT need6.text,
            need6.job_id,
            need6.text_1 AS text,
            need6.repo,
            need6.head_sha,
            need6."coalesce",
            need6."?column?",
            need6."?column?_1" AS "?column?",
            need6.coalesce_1 AS "coalesce",
            need6.read_at,
            need6.read_status,
            need6.coalesce_2 AS "coalesce",
            need6."?column?_2" AS "?column?",
            need6."?column?_3" AS "?column?"
           FROM need6 need6(text, job_id, text_1, repo, head_sha, "coalesce", "?column?", "?column?_1", coalesce_1, read_at, read_status, coalesce_2, "?column?_2", "?column?_3")
        UNION ALL
         SELECT need7.text,
            need7.run_id,
            need7.text_1 AS text,
            need7.repo,
            need7.head_sha,
            need7."coalesce",
            need7.attempt,
            need7."?column?",
            need7.at,
            need7.read_at,
            need7.read_status,
            need7.coalesce_1 AS "coalesce",
            need7."?column?_1" AS "?column?",
            need7."?column?_2" AS "?column?"
           FROM need7 need7(text, run_id, text_1, repo, head_sha, "coalesce", attempt, "?column?", at, read_at, read_status, coalesce_1, "?column?_1", "?column?_2")
        UNION ALL
         SELECT need8.text,
            need8.run_id,
            need8.text_1 AS text,
            need8.repo,
            need8.head_sha,
            need8.check_suite_id,
            need8."?column?",
            need8."?column?_1" AS "?column?",
            need8."coalesce",
            need8.read_at,
            need8.read_status,
            need8.coalesce_1 AS "coalesce",
            need8."?column?_2" AS "?column?",
            need8."?column?_3" AS "?column?"
           FROM need8 need8(text, run_id, text_1, repo, head_sha, check_suite_id, "?column?", "?column?_1", "coalesce", read_at, read_status, coalesce_1, "?column?_2", "?column?_3")
        UNION ALL
         SELECT need9.text,
            need9.check_run_id,
            need9.text_1 AS text,
            need9.repo,
            need9.head_sha,
            need9.check_suite_id,
            need9."?column?",
            need9."?column?_1" AS "?column?",
            need9."coalesce",
            need9.read_at,
            need9.read_status,
            need9.gone,
            need9."?column?_2" AS "?column?",
            need9."?column?_3" AS "?column?"
           FROM need9 need9(text, check_run_id, text_1, repo, head_sha, check_suite_id, "?column?", "?column?_1", "coalesce", read_at, read_status, gone, "?column?_2", "?column?_3")
        UNION ALL
         SELECT need10.text,
            need10.run_id,
            need10.text_1 AS text,
            need10.repo,
            need10.head_sha,
            need10.check_suite_id,
            need10.run_attempt,
            need10."?column?",
            need10."coalesce",
            need10.read_at,
            need10.read_status,
            need10.gone,
            need10."?column?_1" AS "?column?",
            need10."?column?_2" AS "?column?"
           FROM need10 need10(text, run_id, text_1, repo, head_sha, check_suite_id, run_attempt, "?column?", "coalesce", read_at, read_status, gone, "?column?_1", "?column?_2")
        UNION ALL
         SELECT need12.text,
            need12.int8,
            need12.context,
            need12.repo,
            need12.head_sha,
            need12.int8_1 AS int8,
            need12."?column?",
            need12."?column?_1" AS "?column?",
            need12."greatest",
            need12.read_at,
            need12.read_status,
            need12."?column?_2" AS "?column?",
            need12."?column?_3" AS "?column?",
            need12."?column?_4" AS "?column?"
           FROM need12 need12(text, int8, context, repo, head_sha, int8_1, "?column?", "?column?_1", "greatest", read_at, read_status, "?column?_2", "?column?_3", "?column?_4")
        )
 SELECT n.kind,
    n.object_id,
    n.object_name,
    n.repo,
    n.head_sha,
    n.suite_id,
    n.attempt,
    n.need,
    n.origin,
    head.last_delivery_at AS head_last_delivery_at,
    n.read_at,
    n.read_status,
    n.can_hold,
        CASE
            WHEN n.read_at >= n.origin THEN n.origin + '24:00:00'::interval
            ELSE NULL::timestamp with time zone
        END AS gave_up_at,
    n.requests
   FROM needs n
     CROSS JOIN LATERAL ( SELECT GREATEST(( SELECT max(x.last_delivery_at) AS max
                   FROM ci_check_runs x
                  WHERE lower(x.repo) = lower(n.repo) AND x.head_sha = n.head_sha), ( SELECT max(x.last_delivery_at) AS max
                   FROM ci_check_suites x
                  WHERE lower(x.repo) = lower(n.repo) AND x.head_sha = n.head_sha), ( SELECT max(x.last_delivery_at) AS max
                   FROM ci_workflow_runs x
                  WHERE lower(x.repo) = lower(n.repo) AND x.head_sha = n.head_sha), ( SELECT max(x.last_delivery_at) AS max
                   FROM ci_workflow_jobs x
                  WHERE lower(x.repo) = lower(n.repo) AND x.head_sha = n.head_sha), ( SELECT max(x.last_delivery_at) AS max
                   FROM ci_commit_statuses x
                  WHERE lower(x.repo) = lower(n.repo) AND x.head_sha = n.head_sha)) AS last_delivery_at) head
  WHERE NOT n.gone AND n.origin IS NOT NULL;
