-- NewDB writes UTC with a +00:00 suffix. CURRENT_TIMESTAMP writes bare
-- UTC seconds. Removing the suffix makes equal instants tie and preserves
-- all nine fractional digits. The empty key sorts undated posts last.
-- Keep this expression and the eligibility predicates in sync with idx_pages_blog.
-- name: CountBlogPosts :one
SELECT COUNT(*) FROM pages
WHERE status = 'published' AND page_type = 'post' AND exclude_from_lists = 0
  AND (language_code = sqlc.arg(language_code) OR sqlc.arg(language_code) = '')
  AND CAST(coalesce(replace(published_at, '+00:00', ''), '') AS TEXT) <= CAST(sqlc.arg(as_of) AS TEXT);

-- name: ListBlogPosts :many
-- Limit the keys before looking up bodies. The outer ORDER BY preserves
-- the requested order even if SQLite changes its join plan.
WITH selected AS (
    SELECT b.id, CAST(coalesce(replace(b.published_at, '+00:00', ''), '') AS TEXT) AS published_key
    FROM pages AS b
    WHERE b.status = 'published' AND b.page_type = 'post' AND b.exclude_from_lists = 0
      AND (b.language_code = sqlc.arg(language_code) OR sqlc.arg(language_code) = '')
      AND CAST(coalesce(replace(b.published_at, '+00:00', ''), '') AS TEXT) <= CAST(sqlc.arg(as_of) AS TEXT)
    ORDER BY published_key DESC, b.id DESC
    LIMIT sqlc.arg(result_limit) OFFSET sqlc.arg(result_offset)
)
SELECT p.* FROM selected JOIN pages AS p ON p.id = selected.id
ORDER BY selected.published_key DESC, selected.id DESC;
