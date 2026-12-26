-- Satu order Midtrans bisa dicoba bayar beberapa kali, masing-masing dengan transaction_id sendiri. Dengan
-- kunci lama (order, status), "deny" dari kartu yang ditolak menutupi "deny" pembatalan pembayaran yang sudah
-- settlement (reversal), sehingga pembatalan itu dianggap notifikasi dobel. transaction_id ikut jadi kunci.
UPDATE payment_events SET transaction_id = '' WHERE transaction_id IS NULL;
ALTER TABLE payment_events
    ALTER COLUMN transaction_id SET DEFAULT '',
    ALTER COLUMN transaction_id SET NOT NULL,
    DROP CONSTRAINT payment_events_order_id_transaction_status_key,
    ADD CONSTRAINT payment_events_order_status_tx_uniq UNIQUE (order_id, transaction_status, transaction_id);
