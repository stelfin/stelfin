# Telegram Test Fixtures

Each file is a JSON payload written from the Telegram Bot API documented shapes.
Reference: https://core.telegram.org/bots/api#update

| File | Update type | Doc page | Notes |
|------|-------------|----------|-------|
| 01-private-start.json | message (private) | [/start](https://core.telegram.org/bots/api#message) | Private chat /start command |
| 02-group-command-at-bot.json | message (supergroup) | [Commands](https://core.telegram.org/bots/api#message) | Group command with @botname mention |
| 03-command-for-another-bot.json | message (supergroup) | [Commands](https://core.telegram.org/bots/api#message) | /start@otherbot names a different bot |
| 04-reply-to-bot.json | message (supergroup) | [Reply](https://core.telegram.org/bots/api#message) | Reply to a message from this bot |
| 05-forum-topic.json | message (supergroup) | [Forums](https://core.telegram.org/bots/api#message) | Message with message_thread_id |
| 06-text-mention-no-username.json | message (supergroup) | [Mentions](https://core.telegram.org/bots/api#messageentity) | text_mention with user without username |
| 07-edited-message.json | edited_message | [Edited](https://core.telegram.org/bots/api#message) | Edited message — skipped by Parse |
| 08-photo-with-caption.json | message (supergroup) | [Photos](https://core.telegram.org/bots/api#message) | Photo with caption, no text entity |
| 09-new-chat-members.json | message (supergroup) | [Service](https://core.telegram.org/bots/api#message) | new_chat_members service message |
| 10-my-chat-member.json | my_chat_member | [ChatMember](https://core.telegram.org/bots/api#chatmemberupdated) | my_chat_member status update |
| 11-migrate-to-supergroup.json | message (supergroup) | [Migration](https://core.telegram.org/bots/api#message) | migrate_to_chat_id service message |

All payloads use made-up IDs and names. No real user data.
