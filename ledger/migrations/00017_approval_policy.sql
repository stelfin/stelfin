-- +goose Up

-- A treasury's approval policy: how many signers a payment over an amount
-- needs, whose signature it needs, who may be paid at all, and how long a new
-- payee waits before they can be.
--
-- A policy is put in force the way a connector's grant is: the treasury's
-- signers sign a statement of the whole of it, at the weight a payment takes.
-- No chat role can change it alone. Each version is kept, with the envelope
-- that put it in force, so who agreed to which rules, and when, can be checked
-- later without taking this deployment's word.
ALTER TABLE auth_challenges DROP CONSTRAINT auth_challenges_purpose_check;
ALTER TABLE auth_challenges ADD CONSTRAINT auth_challenges_purpose_check
    CHECK (purpose IN ('link_member', 'link_treasury', 'grant_connector', 'set_policy'));

CREATE TABLE approval_policies (
    id            bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    org_id        bigint      NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    treasury_id   bigint      NOT NULL REFERENCES org_treasuries (id) ON DELETE CASCADE,

    -- The version this request would become. A request is made against the
    -- version in force when it was asked for, and is refused if another was
    -- put in force first: signing the whole of a policy that has since
    -- changed would quietly undo the change.
    version       int         NOT NULL CHECK (version > 0),
    rules         jsonb       NOT NULL,

    -- The text the signers were shown, exactly, and its hash.
    statement        text     NOT NULL CHECK (statement <> ''),
    statement_digest text     NOT NULL CHECK (statement_digest ~ '^[0-9a-f]{64}$'),

    challenge_hash text       NOT NULL CHECK (challenge_hash ~ '^[0-9a-f]{64}$'),
    signed_xdr     text       NOT NULL DEFAULT '',
    signed_by      text[]     NOT NULL DEFAULT '{}',

    requested_by  bigint      NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    in_force_at   timestamptz,

    FOREIGN KEY (requested_by, org_id) REFERENCES members (id, org_id),

    CONSTRAINT approval_policies_in_force_means_signed
        CHECK (in_force_at IS NULL OR (signed_xdr <> '' AND cardinality(signed_by) > 0))
);

CREATE UNIQUE INDEX approval_policies_challenge_key ON approval_policies (challenge_hash);

-- The versions in force are a line: one of each number per treasury.
CREATE UNIQUE INDEX approval_policies_version_key
    ON approval_policies (treasury_id, version) WHERE in_force_at IS NOT NULL;

-- When each listed payee can first be paid. Written when a policy that lists
-- them is put in force, and kept while every later version still lists them,
-- so changing an unrelated rule does not start a payee's wait again. A payee
-- taken off the list and put back waits again.
CREATE TABLE policy_payees (
    treasury_id  bigint      NOT NULL REFERENCES org_treasuries (id) ON DELETE CASCADE,
    address      text        NOT NULL CHECK (address ~ '^G[A-Z2-7]{55}$'),
    payable_from timestamptz NOT NULL,
    PRIMARY KEY (treasury_id, address)
);

-- +goose Down
DROP TABLE policy_payees;
DROP TABLE approval_policies;
DELETE FROM auth_challenges WHERE purpose = 'set_policy';
ALTER TABLE auth_challenges DROP CONSTRAINT auth_challenges_purpose_check;
ALTER TABLE auth_challenges ADD CONSTRAINT auth_challenges_purpose_check
    CHECK (purpose IN ('link_member', 'link_treasury', 'grant_connector'));
