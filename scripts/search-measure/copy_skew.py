"""Find search items whose exported rows can disagree about the item's state."""

from datetime import date, datetime, time, timedelta, timezone

# A document's live blocks have no removal marker: deleted blocks leave this table.
_WINDOWS = {"doc": ("document", "artifact_id", "document_block", "true"),
            "comment": ("comment", "comment_id", "comment_block", "removed_at IS NULL"),
            "message": ("message", "message_id", "message_block", "removed_at IS NULL"),
            "ask": ("ask", "ask_id", "ask_part", "removed_at IS NULL")}
_TIMES = {
    "issues": ("issue", "key", "created_at, updated_at, closed_at"),
    "artifacts": ("doc", "id", "created_at"),
    "artifact_versions": ("doc", "artifact_id", "created_at"),
    "document_search": ("doc", "artifact_id", "created_at"),
    "document_blocks": ("doc", "artifact_id", "created_at, changed_at"),
    "document_block_versions": ("doc", "artifact_id", "windows_owed_at, store_owed_at"),
    "comments": ("comment", "id", "created_at, edited_at, deleted_at"),
    "messages": ("message", "id", "created_at, edited_at, deleted_at"),
    "asks": ("ask", "id", "created_at, edited_at, (answer->>'at')::timestamptz, (resolution->>'at')::timestamptz"),
}
for _kind in ("comment", "message", "ask"):
    _owner = _kind + "_id"
    _TIMES[_kind + "_blocks"] = (_kind, _owner, "created_at, made_at, changed_at, removed_at")
    _TIMES[_kind + "_block_state"] = (_kind, _owner, "owed_at, windows_owed_at")

_DELETED_OWNERS = {table: fields[:2] for table, fields in _TIMES.items()} | {
    "document_block_texts": ("doc", "artifact_id"),
    "comment_block_texts": ("comment", "comment_id"),
    "ask_block_texts": ("ask", "ask_id"),
    "embedding_issue_sources": ("issue", "key"),
}
_KINDS = {"document": "doc", "document_block": "doc", "comment_block": "comment",
          "message_block": "message", "ask_part": "ask"}
_ITEM_KINDS = frozenset(("issue", "doc", "comment", "message", "ask"))


def _query():
    recent = "greatest({columns}) >= :'window_start'::timestamptz"
    doc_only = {"artifacts": " AND kind = 'doc'", "artifact_versions":
                " AND EXISTS (SELECT 1 FROM public.artifacts a WHERE a.id = artifact_id AND a.kind = 'doc')"}
    sources = [f"SELECT '{kind}:' || {column}::text AS item FROM public.{table} WHERE "
               + recent.format(columns=columns) + doc_only.get(table, "")
               for table, (kind, column, columns) in _TIMES.items()]
    kinds = " ".join(f"WHEN '{src}' THEN '{dst}'" for src, dst in _KINDS.items())
    sources.append("SELECT (CASE kind " + kinds + " ELSE kind END) || ':' || split_part(id, '#', 1) "
                   "FROM public.embeddings WHERE " + recent.format(
                       columns="created_at, pending_since, next_attempt_at, embedded_at"))
    for table, number in (("document_blocks", "changed_version"), ("document_block_versions", "version")):
        sources.append(f"SELECT 'doc:' || d.artifact_id::text FROM public.{table} d WHERE d.{number} IS NOT NULL "
                       "AND NOT EXISTS (SELECT 1 FROM public.artifact_versions v "
                       f"WHERE v.artifact_id = d.artifact_id AND v.number = d.{number})")
    for kind, (table, owner, window, live) in _WINDOWS.items():
        sources.append(f"SELECT '{kind}:' || b.{owner}::text FROM public.{table}_blocks b WHERE {live} "
                       f"AND NOT EXISTS (SELECT 1 FROM public.embeddings e WHERE e.kind = '{window}' "
                       f"AND split_part(e.id, '#', 1) = b.{owner}::text)")
    return "\nUNION\n".join(sources) + ";"


SKEW_SQL = _query()


def _deleted_item(row):
    table = row["table"].removeprefix("public.")
    key = row["row_key"]
    if (table == "artifacts" and key.get("kind") != "doc"
            or table == "artifact_versions" and key.get("document") is not True):
        return None
    if table in _DELETED_OWNERS:
        kind, column = _DELETED_OWNERS[table]
        identifier = key.get(column)
    elif table in ("search_items", "embeddings"):
        kind = _KINDS.get(key["kind"], key["kind"])
        identifier = key["id"].split("#", 1)[0] if table == "embeddings" else key["id"]
    else:
        return None
    if kind in _ITEM_KINDS and isinstance(identifier, str) and identifier:
        return f"{kind}:{identifier}"
    return None


def collect(psql, night, report):
    window_start = (datetime.combine(date.fromisoformat(night), time(), timezone.utc) - timedelta(hours=1)).isoformat()
    items = set(psql(SKEW_SQL, window_start=window_start).splitlines())
    items.update(item for row in report if row["kind"] == "deleted" and "row_key" in row
                 and (item := _deleted_item(row)))
    return {"window_start": window_start, "count": len(items), "items": sorted(items)}
