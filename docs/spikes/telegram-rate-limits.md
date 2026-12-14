# Telegram rate-limit findings

Reviewed on 2026-12-12. This note separates Telegram's published rules from observations in rex-tg and recommendations.

## Summary

Telegram publishes limits for sending messages. The Bot API does not publish a specific call rate for `editForumTopic`. The long `editForumTopic` hold in the current incident is confirmed, but its trigger is not.

A long Telegram hold applies to chat-writing methods, not only the method that received the 429. It can also delay `createForumTopic`. A terminal session started while rex-tg is running gets a topic after its session resolves; sessions already running at daemon startup and known unlinked sessions stay manual. Opening those sessions from `/agents` can wait behind a Telegram hold.

## Published Telegram rules

The [Bots FAQ](https://core.telegram.org/bots/faq#my-bot-is-hitting-limits-how-do-i-avoid-this) says:

- Avoid sending more than one message per second in one chat. Short bursts may be allowed, but repeated overages eventually receive 429 errors.
- A group cannot receive more than 20 messages per minute from a bot.
- Bulk notifications are limited to about 30 messages per second by default. Telegram recommends spreading bulk notifications over longer intervals when paid broadcasts are not enabled.

These figures describe message sending. The [`editForumTopic` reference](https://core.telegram.org/bots/api/methods/editforumtopic.md) describes topic edits and permissions, but publishes no per-second, per-minute, daily, or per-topic quota. Do not present the FAQ's message rates as official edit limits.

The Bot API's [`ResponseParameters.retry_after`](https://core.telegram.org/bots/api/types/responseparameters.md) is the number of seconds left before the request can be repeated after exceeding flood control. When Telegram provides it, wait at least that long.

## Follow-up: idle traffic (2026-12-14)

A fake Bot API test with five unchanged topics and no user messages reproduced 600 `editForumTopic` calls in one simulated hour on v0.6.38 and v0.6.44, versus zero on v0.6.37. Disabling only periodic verification returned the count to zero. The live `/agents` list could also edit its age labels without a state change. Neither result proves which calls Telegram counts toward a long wait.

The fix removes periodic topic probes and skips automatic list edits when only ages change. Checks on open and after a missing-topic error remain. The daemon now logs aggregate HTTP attempt counts and the source of a 429. The hold policy is unchanged.

## Behavior at the time of the original review (2026-12-12)

- A long `retry_after` (five minutes or more) creates a client-wide chat-write hold. Read-only methods such as `getUpdates` continue. Topic creation and edits are not exempt.
- A held `Sender.Call` waits and retries after the hold. The call is in memory; a daemon restart cancels it. The hold itself is persisted, so a user can reopen an agent after a restart.
- Topic verification runs with the 30-second name sync. It checks up to 10 open topics per pass by calling `editForumTopic` with the saved name. This is more than a name comparison: it is also how rex-tg detects a deleted topic.
- The default sender budget is one request per second with a burst of five. After idle time, a verification pass can use several requests close together. This is a possible contributor, not proof of Telegram's trigger.
- Local logs contain 429s on more than one method, including `getUpdates`, `sendChatAction`, and message/topic edits. The logs do not include successful per-topic verification calls, so they cannot establish the exact request volume before a hold.
- The hold log identifies the method that received the 429. It does not establish what other traffic contributed to Telegram's decision. No edit-specific Telegram quota was found in the official references.

## New sessions and Telegram topics

A terminal session started after rex-tg starts is registered as an agent and automatically gets a Telegram topic after its session resolves. Sessions already running at daemon startup, and known unlinked sessions, stay manual and can be opened from `/agents`. A session that takes over a pane with an open topic keeps that topic.

The Mini App's **New agent** action uses the same launch flow as `/new`. Rex tab creation returns before a session is necessarily resolved. rex-tg opens the topic only after it finds the agent's session. A recognized process without a session may appear as **waiting for session**; no topic is created yet.

If the user requests Open while a long hold is active, `createForumTopic` is locally held and `Sender.Call` waits for the hold to end. If the daemon stays up, it retries. If the daemon restarts, reopen the agent from `/agents` after the hold. A 429 is a known rejection, so waiting is safe. An unknown outcome is different: Telegram may have created the topic, so do not retry automatically without checking.

## Original recommendations

1. Keep honoring `retry_after`. Never retry an unknown create or send outcome on a guess.
2. Reduce unnecessary topic probes. Consider a slower, smaller round-robin check, while keeping checks after a failed send and when the user opens a topic. This is a risk-reduction measure, not a documented Telegram quota.
3. Consider reducing the sender burst from five to one. This would smooth all chat-writing calls, at the cost of more delay. Test this separately; it is not an official limit for edits.
4. Log the operation source and outcome for topic checks and topic creation, including API code, `retry_after`, local-hold status, and elapsed time. Do not log message text, tokens, chat/message IDs, transcript paths, or raw API descriptions.
5. If topic creation must survive daemon restarts, persist only operations Telegram definitively rejected with a 429 and retry them after the saved hold. Keep unknown outcomes user-confirmed to avoid duplicate topics.

## Sources

- [Bots FAQ — rate limits](https://core.telegram.org/bots/faq#my-bot-is-hitting-limits-how-do-i-avoid-this)
- [Bot API — `editForumTopic`](https://core.telegram.org/bots/api/methods/editforumtopic.md)
- [Bot API — `ResponseParameters`](https://core.telegram.org/bots/api/types/responseparameters.md)
