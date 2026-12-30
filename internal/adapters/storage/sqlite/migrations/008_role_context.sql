ALTER TABLE processed_updates ADD COLUMN profile_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE processed_updates ADD COLUMN requested_tool TEXT NOT NULL DEFAULT '';
ALTER TABLE processed_updates ADD COLUMN allow_proposals INTEGER NOT NULL DEFAULT 0;
ALTER TABLE conversation_messages ADD COLUMN profile_id TEXT NOT NULL DEFAULT 'default';

-- Preserve every existing checkpoint under the original profile. The migration
-- runs in the same transaction as the schema version update.
CREATE TABLE scoped_model_contexts (
    chat_id INTEGER NOT NULL,
    thread_id INTEGER NOT NULL,
    profile_id TEXT NOT NULL,
    through_message_order INTEGER NOT NULL,
    items_json TEXT NOT NULL,
    updated_at REAL NOT NULL DEFAULT (julianday('now')),
    PRIMARY KEY (chat_id, thread_id, profile_id),
    FOREIGN KEY (chat_id, thread_id) REFERENCES conversations (chat_id, thread_id)
);

INSERT INTO scoped_model_contexts
    (chat_id, thread_id, profile_id, through_message_order, items_json, updated_at)
SELECT chat_id, thread_id, 'default', through_message_order, items_json, updated_at
FROM model_contexts;

DROP TABLE model_contexts;
ALTER TABLE scoped_model_contexts RENAME TO model_contexts;

CREATE INDEX conversation_profile_history_idx
    ON conversation_messages (chat_id, thread_id, profile_id, archive_order);
