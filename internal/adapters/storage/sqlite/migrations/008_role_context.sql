ALTER TABLE processed_updates ADD COLUMN profile_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE processed_updates ADD COLUMN requested_tool TEXT NOT NULL DEFAULT '';
ALTER TABLE processed_updates ADD COLUMN allow_proposals INTEGER NOT NULL DEFAULT 0;
ALTER TABLE conversation_messages ADD COLUMN profile_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE model_contexts ADD COLUMN profile_id TEXT NOT NULL DEFAULT 'default';

CREATE INDEX conversation_profile_history_idx
    ON conversation_messages (chat_id, thread_id, profile_id, archive_order);
