-- +goose Up

-- Every change to a workspace's ceilings, and who made it. The ceilings in
-- force stay on orgs; this is their history, and its version number is what a
-- change is built on, so two built on the same one cannot both be applied.
CREATE TABLE spend_limit_versions (
    org_id                  bigint      NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    version                 int         NOT NULL CHECK (version > 0),
    payment_ceiling_stroops bigint      NOT NULL CHECK (payment_ceiling_stroops >= 0),
    daily_ceiling_stroops   bigint      NOT NULL CHECK (daily_ceiling_stroops >= 0),
    changed_by              bigint      NOT NULL,
    created_at              timestamptz NOT NULL DEFAULT now(),

    PRIMARY KEY (org_id, version),
    FOREIGN KEY (changed_by, org_id) REFERENCES members (id, org_id)
);

-- +goose Down
DROP TABLE spend_limit_versions;
