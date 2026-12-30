-- A request may write none of these tables, and only an insert takes a number from their sequences. With a right on one it
-- could read how many rows the server wrote, and set the sequence back, so that the server's next insert fails.
revoke all on sequence
    public.backlink_marks_id_seq,
    public.backlink_pending_id_seq,
    public.check_states_owed_id_seq,
    public.delivery_changes_pending_id_seq,
    public.live_undelivered_marks_owed_id_seq,
    public.meaning_vectors_owner_repairs_id_seq,
    public.pull_request_item_claim_marks_id_seq,
    public.request_key_steps_id_seq,
    public.search_coverage_deltas_id_seq,
    public.search_items_queue_id_seq,
    public.search_term_queue_id_seq,
    public.writing_check_events_id_seq
from public, dispatch_app, dispatch_row_limited;
