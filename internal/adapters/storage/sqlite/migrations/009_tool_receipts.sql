CREATE TABLE tool_receipts (
    update_id INTEGER PRIMARY KEY,
    chat_id INTEGER NOT NULL,
    thread_id INTEGER NOT NULL,
    source_message_id INTEGER NOT NULL,
    author_id INTEGER NOT NULL,
    tool_name TEXT NOT NULL,
    result_id TEXT NOT NULL,
    created_at REAL NOT NULL DEFAULT (julianday('now'))
);

CREATE INDEX tool_receipts_cleanup_idx ON tool_receipts(created_at, update_id);
