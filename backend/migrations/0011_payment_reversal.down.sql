-- Kunci lama hanya mengizinkan satu baris per (order, status): simpan yang pertama diterima.
DELETE FROM payment_events a USING payment_events b
WHERE a.order_id = b.order_id AND a.transaction_status = b.transaction_status AND a.id > b.id;
ALTER TABLE payment_events
    DROP CONSTRAINT payment_events_order_status_tx_uniq,
    ALTER COLUMN transaction_id DROP NOT NULL,
    ALTER COLUMN transaction_id DROP DEFAULT,
    ADD CONSTRAINT payment_events_order_id_transaction_status_key UNIQUE (order_id, transaction_status);
