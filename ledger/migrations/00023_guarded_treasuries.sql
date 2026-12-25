-- +goose Up

-- A third kind of treasury: a smart account whose own rules decide what its
-- members may pay, alone or together. A C-address like 'contract', and kept
-- apart from it because nothing is voted on: a payment is signed for, and the
-- network checks it against the account's rules.
ALTER TABLE org_treasuries DROP CONSTRAINT org_treasuries_kind_check;
ALTER TABLE org_treasuries ADD CONSTRAINT org_treasuries_kind_check
    CHECK (kind IN ('classic', 'contract', 'guarded'));

ALTER TABLE org_treasuries DROP CONSTRAINT org_treasuries_kind_matches_address;
ALTER TABLE org_treasuries ADD CONSTRAINT org_treasuries_kind_matches_address CHECK (
    (kind = 'classic' AND address LIKE 'G%' AND contract_id IS NULL) OR
    (kind IN ('contract', 'guarded') AND address LIKE 'C%' AND contract_id = address)
);

-- +goose Down
-- The books keep what these treasuries did; only the link to them goes.
DELETE FROM org_treasuries WHERE kind = 'guarded';

ALTER TABLE org_treasuries DROP CONSTRAINT org_treasuries_kind_matches_address;
ALTER TABLE org_treasuries ADD CONSTRAINT org_treasuries_kind_matches_address CHECK (
    (kind = 'classic'  AND address LIKE 'G%' AND contract_id IS NULL) OR
    (kind = 'contract' AND address LIKE 'C%' AND contract_id = address)
);

ALTER TABLE org_treasuries DROP CONSTRAINT org_treasuries_kind_check;
ALTER TABLE org_treasuries ADD CONSTRAINT org_treasuries_kind_check
    CHECK (kind IN ('classic', 'contract'));
