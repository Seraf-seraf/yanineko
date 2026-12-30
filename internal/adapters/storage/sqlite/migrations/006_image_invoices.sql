ALTER TABLE image_orders ADD COLUMN invoice_expires_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE image_orders ADD COLUMN invoice_id INTEGER NOT NULL DEFAULT 0;
ALTER TABLE image_orders ADD COLUMN invoice_payer_id INTEGER NOT NULL DEFAULT 0;

CREATE UNIQUE INDEX image_orders_invoice_idx
    ON image_orders (provider_id, invoice_id) WHERE invoice_id > 0;

CREATE UNIQUE INDEX image_order_operations_one_live_purchase_idx
    ON image_order_operations (order_id) WHERE purpose = 'purchase' AND status <> 'rejected';
DROP INDEX image_order_operations_one_purchase_idx;
