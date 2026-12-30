ALTER TABLE image_orders ADD COLUMN public_number TEXT COLLATE NOCASE;

CREATE UNIQUE INDEX image_orders_public_number_idx
    ON image_orders (bot_id, public_number);
