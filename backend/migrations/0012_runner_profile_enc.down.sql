DROP INDEX IF EXISTS orders_buyer_idx;
ALTER TABLE runner_profiles
    DROP COLUMN id_number_enc,
    ADD COLUMN id_number text;
