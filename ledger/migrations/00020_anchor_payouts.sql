-- +goose Up

-- A payment to a bank account through an anchor. What is kept is the anchor's
-- id for it and what it said it would pay; the bank details and identity of
-- whoever is paid stay with the anchor.
CREATE TABLE anchor_payouts (
    id            bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    org_id        bigint      NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    treasury_id   bigint      NOT NULL REFERENCES org_treasuries (id) ON DELETE CASCADE,
    created_by    bigint      NOT NULL REFERENCES members (id) ON DELETE CASCADE,
    anchor        text        NOT NULL,
    anchor_txn_id text        NOT NULL CHECK (anchor_txn_id <> ''),
    status        text        NOT NULL,
    amount        bigint      NOT NULL CHECK (amount > 0),
    fee           text        NOT NULL DEFAULT '',
    receives      text        NOT NULL DEFAULT '',
    price         text        NOT NULL DEFAULT '',
    quote_id      text        NOT NULL DEFAULT '',
    quote_expires timestamptz,
    -- What the anchor's transaction record says, when it is not what it quoted.
    stated        text        NOT NULL DEFAULT '',
    proposal_id   bigint      REFERENCES proposals (id) ON DELETE SET NULL,
    -- Who asked and where, so that progress can be reported to them.
    user_id       text        NOT NULL,
    channel       text        NOT NULL,
    space_id      text        NOT NULL,
    thread_id     text        NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now(),
    UNIQUE (anchor, anchor_txn_id)
);

CREATE INDEX anchor_payouts_org_idx ON anchor_payouts (org_id, id DESC);

-- +goose Down
DROP TABLE anchor_payouts;
