CREATE OR REPLACE VIEW events.repository_ci_queue_times
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT lower({repository:String}) AS repository, pull_request, first_entered_at, merged_at,
    arraySum(arrayMap((move, next_at) -> if(move.1 = 'enqueued', dateDiff('millisecond', move.2, next_at) / 1000, 0),
        moves, arrayPushBack(arrayPopFront(arrayMap(move -> move.2, moves)), merged_at))) AS queue_seconds,
    entries, removals
FROM (
    SELECT pull_request, arraySort(move -> (move.2, move.1), groupArray((action, at))) AS moves, min(at) AS first_entered_at,
        assumeNotNull(any(merge_at)) AS merged_at, countIf(action = 'enqueued') AS entries, countIf(action = 'dequeued' AND is_merge = 0) AS removals
    FROM (
        SELECT pull_request, action, at, is_merge, merged_at AS merge_at
        FROM events.repository_ci_queue_moves(repository = {repository:String})
        WHERE merged_at >= {since:DateTime64(3, 'UTC')} AND merged_at < {until:DateTime64(3, 'UTC')} AND at <= merged_at
    )
    GROUP BY pull_request
    HAVING entries > 0
);
