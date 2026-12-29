CREATE TABLE image_orders (
    id TEXT PRIMARY KEY NOT NULL,
    bot_id INTEGER NOT NULL CHECK (bot_id > 0),
    author_id INTEGER NOT NULL CHECK (author_id > 0),
    update_id INTEGER NOT NULL CHECK (update_id > 0),
    source_id INTEGER NOT NULL CHECK (source_id > 0),
    chat_id INTEGER NOT NULL CHECK (chat_id <> 0),
    thread_id INTEGER NOT NULL DEFAULT 0 CHECK (thread_id >= 0),
    card_id INTEGER NOT NULL DEFAULT 0 CHECK (card_id >= 0),
    delivery_id INTEGER NOT NULL DEFAULT 0 CHECK (delivery_id >= 0),
    state TEXT NOT NULL CHECK (state IN (
        'draft','offering','offered','queued','charging','charge_unknown','paid','generating',
        'ready','sending','delivery_unknown','refund_due','refunding','refund_unknown',
        'refunded','sent','declined','canceled','expired'
    )),
    prompt TEXT NOT NULL,
    orientation TEXT NOT NULL DEFAULT '' CHECK (orientation IN ('','landscape','portrait')),
    quote_rate TEXT NOT NULL DEFAULT '',
    quote_amount INTEGER NOT NULL DEFAULT 0 CHECK (quote_amount >= 0),
    quote_fee INTEGER NOT NULL DEFAULT 0 CHECK (quote_fee >= 0),
    provider_id INTEGER NOT NULL DEFAULT 0 CHECK (provider_id >= 0),
    purchase_request_id TEXT NOT NULL DEFAULT '',
    purchase_operation_id INTEGER NOT NULL DEFAULT 0 CHECK (purchase_operation_id >= 0),
    purchase_attempt INTEGER NOT NULL DEFAULT 0 CHECK (purchase_attempt >= 0),
    purchase_rejection TEXT NOT NULL DEFAULT '',
    refund_request_id TEXT NOT NULL DEFAULT '',
    refund_operation_id INTEGER NOT NULL DEFAULT 0 CHECK (refund_operation_id >= 0),
    refund_attempt INTEGER NOT NULL DEFAULT 0 CHECK (refund_attempt >= 0),
    refund_rejection TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL CHECK (created_at > 0),
    choose_by INTEGER NOT NULL CHECK (choose_by > 0),
    start_by INTEGER NOT NULL DEFAULT 0 CHECK (start_by >= 0),
    generate_by INTEGER NOT NULL DEFAULT 0 CHECK (generate_by >= 0),
    deliver_by INTEGER NOT NULL DEFAULT 0 CHECK (deliver_by >= 0),
    retry_by INTEGER NOT NULL DEFAULT 0 CHECK (retry_by >= 0),
    next_at INTEGER NOT NULL CHECK (next_at >= 0),
    lease_until INTEGER NOT NULL DEFAULT 0 CHECK (lease_until >= 0),
    owner TEXT NOT NULL DEFAULT '',
    version INTEGER NOT NULL CHECK (version > 0),
    retries INTEGER NOT NULL DEFAULT 0 CHECK (retries >= 0),
    failure TEXT NOT NULL DEFAULT '',
    jpeg BLOB,
    jpeg_sha256 BLOB,
    prepared_by TEXT NOT NULL DEFAULT '',
    CHECK ((jpeg IS NULL AND jpeg_sha256 IS NULL) OR
           (jpeg IS NOT NULL AND jpeg_sha256 IS NOT NULL AND length(jpeg_sha256) = 32 AND length(jpeg) > 0)),
    UNIQUE (bot_id, update_id),
    UNIQUE (bot_id, chat_id, thread_id, source_id)
);

CREATE UNIQUE INDEX image_orders_one_active_author_idx
    ON image_orders (bot_id, author_id)
    WHERE state IN ('queued','charging','charge_unknown','paid',
                    'generating','ready','sending','delivery_unknown','refund_due','refunding','refund_unknown');

CREATE INDEX image_orders_due_idx
    ON image_orders (bot_id, next_at, state, created_at)
    WHERE state NOT IN ('refunded','sent','declined','canceled','expired');

CREATE UNIQUE INDEX image_orders_purchase_operation_idx
    ON image_orders (bot_id, purchase_operation_id) WHERE purchase_operation_id > 0;

CREATE UNIQUE INDEX image_orders_refund_operation_idx
    ON image_orders (bot_id, refund_operation_id) WHERE refund_operation_id > 0;

CREATE TABLE image_order_operations (
    id INTEGER PRIMARY KEY,
    order_id TEXT NOT NULL REFERENCES image_orders(id) ON DELETE CASCADE,
    bot_id INTEGER NOT NULL CHECK (bot_id > 0),
    purpose TEXT NOT NULL CHECK (purpose IN ('purchase','refund')),
    attempt INTEGER NOT NULL CHECK (attempt > 0),
    request_id TEXT,
    operation_id INTEGER CHECK (operation_id > 0),
    original_operation_id INTEGER NOT NULL DEFAULT 0 CHECK (original_operation_id >= 0),
    rate TEXT NOT NULL DEFAULT '',
    amount_minor INTEGER NOT NULL CHECK (amount_minor >= 0),
    fee_minor INTEGER NOT NULL CHECK (fee_minor >= 0),
    total_minor INTEGER NOT NULL CHECK (total_minor >= 0),
    status TEXT NOT NULL CHECK (status IN ('pending','unknown','rejected','confirmed','superseded')),
    rejection TEXT NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL CHECK (updated_at > 0),
    UNIQUE (order_id, purpose, attempt),
    CHECK ((purpose = 'purchase' AND amount_minor + fee_minor = total_minor AND total_minor > 0 AND original_operation_id = 0) OR
           (purpose = 'refund' AND original_operation_id > 0 AND (amount_minor = 0 OR amount_minor + fee_minor = total_minor)))
);

CREATE UNIQUE INDEX image_order_operations_request_idx
    ON image_order_operations (bot_id, request_id) WHERE request_id IS NOT NULL;

CREATE UNIQUE INDEX image_order_operations_operation_idx
    ON image_order_operations (bot_id, operation_id) WHERE operation_id IS NOT NULL;

CREATE UNIQUE INDEX image_order_operations_one_confirmed_idx
    ON image_order_operations (order_id, purpose) WHERE status = 'confirmed';

CREATE UNIQUE INDEX image_order_operations_one_purchase_idx
    ON image_order_operations (order_id) WHERE purpose = 'purchase';

CREATE UNIQUE INDEX image_order_operations_one_active_refund_idx
    ON image_order_operations (order_id) WHERE purpose = 'refund' AND status IN ('pending','unknown','rejected');

CREATE INDEX image_order_operations_pending_idx
    ON image_order_operations (bot_id, status, updated_at) WHERE status <> 'confirmed';
