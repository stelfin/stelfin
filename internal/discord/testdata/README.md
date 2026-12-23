# Discord Test Fixtures

Each file is a JSON payload written from the Discord interaction payload documented shapes.
Source: https://discord.com/developers/docs/interactions

| File | Interaction type | Doc page | Notes |
|------|-----------------|----------|-------|
| 01-ping.json | PING (liveness check) | [/interactions](https://discord.com/developers/docs/interactions/receiving-and-responding) | Empty body |
| 02-guild-command-string.json | slash command (string option) | [/interactions](https://discord.com/developers/docs/interactions/slash-commands) | String option |
| 03-guild-command-integer.json | slash command (integer option) | [/interactions](https://discord.com/developers/docs/interactions/slash-commands) | Integer option |
| 04-guild-command-user.json | slash command (user option with resolved block) | [/interactions](https://discord.com/developers/docs/interactions/slash-commands) | User option w/ resolved |
| 05-dm-command-string.json | slash command (DM, user not member) | [/interactions](https://discord.com/developers/docs/interactions/slash-commands) | DM context, user only |
| 06-autocomplete.json | autocomplete interaction | [/interactions](https://discord.com/developers/docs/interactions/autocomplete) | Autocomplete payload |
| 07-button-interaction.json | button component interaction | [/interactions](https://discord.com/developers/docs/interactions/message-components) | Component custom_id |
| 08-command-from-bot.json | command from bot user | [/interactions](https://discord.com/developers/docs/interactions/application-commands) | is_bot=true |
| 09-modal-interaction.json | modal submission | [/interactions](https://discord.com/developers/docs/interactions/modal-dialogs) | custom_id + text input |

All payloads use made-up snowflakes and names. No real user data.
