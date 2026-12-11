"""Build allowed live candidate inputs and map their positions back to search hits."""

import http.client
import urllib.error


def _document(row, position):
    owner = row.get("owner") or {}
    issue_owned = owner.get("kind") == "issue" or bool(owner.get("key"))
    document_name = ""
    if row["kind"] == "document":
        source = (row.get("artifact") or {}) if issue_owned else owner
        document_name = source.get("name") or ""
    return {
        "position": position,
        "kind": row["kind"],
        "owner_key": (owner.get("key") or "") if issue_owned else "",
        "owner_title": (owner.get("title") or "") if issue_owned else "",
        "document_name": document_name,
        "snippet": row.get("snippet") or "",
    }


def measurement_hook(candidate):
    """Adapt candidate(query, project, documents) to the runner's live result hook.

    The candidate returns a list of zero-based positions. Omitted hits follow in their
    original order; an invalid order or a transport failure keeps the whole original order.
    Query and project are call inputs only. This adapter records no text, timing or errors.
    """
    def rerank(query, project, results):
        documents = [_document(row, position) for position, row in enumerate(results)]
        try:
            order = candidate(query, project, documents)
        except urllib.error.HTTPError as error:
            error.close()
            return results
        except (OSError, http.client.HTTPException):
            return results
        if not isinstance(order, list):
            return results
        seen = set()
        for position in order:
            if type(position) is not int or not 0 <= position < len(results) or position in seen:
                return results
            seen.add(position)
        if not order:
            return results
        ordered = [results[position] for position in order]
        ordered.extend(row for position, row in enumerate(results) if position not in seen)
        return ordered

    return rerank
