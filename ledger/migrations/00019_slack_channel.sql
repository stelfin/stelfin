-- +goose Up

-- Slack is a third chat channel.
ALTER TABLE org_spaces DROP CONSTRAINT org_spaces_channel_check;
ALTER TABLE org_spaces ADD CONSTRAINT org_spaces_channel_check
    CHECK (channel IN ('telegram', 'discord', 'slack'));

ALTER TABLE user_identities DROP CONSTRAINT user_identities_channel_check;
ALTER TABLE user_identities ADD CONSTRAINT user_identities_channel_check
    CHECK (channel IN ('telegram', 'discord', 'slack'));

ALTER TABLE role_bindings DROP CONSTRAINT role_bindings_channel_check;
ALTER TABLE role_bindings ADD CONSTRAINT role_bindings_channel_check
    CHECK (channel IN ('telegram', 'discord', 'slack'));

-- +goose Down
ALTER TABLE org_spaces DROP CONSTRAINT org_spaces_channel_check;
ALTER TABLE org_spaces ADD CONSTRAINT org_spaces_channel_check
    CHECK (channel IN ('telegram', 'discord'));

ALTER TABLE user_identities DROP CONSTRAINT user_identities_channel_check;
ALTER TABLE user_identities ADD CONSTRAINT user_identities_channel_check
    CHECK (channel IN ('telegram', 'discord'));

ALTER TABLE role_bindings DROP CONSTRAINT role_bindings_channel_check;
ALTER TABLE role_bindings ADD CONSTRAINT role_bindings_channel_check
    CHECK (channel IN ('telegram', 'discord'));
