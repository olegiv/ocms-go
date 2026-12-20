-- +goose Up
-- Keep the blog keys in display order. Include language for scoped reads
-- without fetching article bodies while counting or skipping earlier pages.
CREATE INDEX idx_pages_blog ON pages (
    CAST(coalesce(replace(published_at, '+00:00', ''), '') AS TEXT) DESC, id DESC, language_code
) WHERE status = 'published' AND page_type = 'post' AND exclude_from_lists = 0;

-- +goose Down
DROP INDEX idx_pages_blog;
