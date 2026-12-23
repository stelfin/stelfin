-- +goose Up

-- Who was outside on the other end of a movement, and what the transaction's
-- memo said. Beside the ledger rather than in it: neither is part of what
-- balances, and movements booked before this have no row.
CREATE TABLE ledger_counterparties (
    transaction_id bigint PRIMARY KEY REFERENCES ledger_transactions (id),
    address        text   NOT NULL CHECK (address <> ''),
    memo_type      text   NOT NULL DEFAULT '',
    memo           text   NOT NULL DEFAULT ''
);

CREATE TRIGGER ledger_counterparties_immutable
    BEFORE UPDATE OR DELETE ON ledger_counterparties
    FOR EACH ROW EXECUTE FUNCTION ledger_reject_mutation();

-- +goose Down

DROP TABLE ledger_counterparties;
