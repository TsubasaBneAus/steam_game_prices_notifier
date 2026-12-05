# Price drop notification

Price drop notification sends a formatted Discord webhook alert whenever an existing Notion database game's current Steam price is lower than or equal to its recorded lowest price, then updates Notion's `Lowest Price` to the new current price.

## Sub-features

- `notify-price-drop` sends a Discord alert when current price is strictly lower than recorded lowest price and updates Notion's `Lowest Price`.
- `notify-price-equal` sends a Discord alert when current price equals recorded lowest price.
- `notify-suppressed` sends no Discord webhook when `Lowest Price` is `null` or current price is higher than recorded lowest price.
- `notify-sort-and-chunk` sorts notified titles ascending and splits payloads into separate Discord messages of at most 10 games each.

## How to get to it (user POV)

- Wait for the daily Amazon EventBridge schedule (`cron(0 9 * * ? *)`, 18:00 JST) to invoke `steam-game-prices-notifier-lambda` after populating `Lowest Price` in Notion.
- Trigger `steam-game-prices-notifier-lambda` manually from the AWS Lambda Console or AWS CLI.

## Driving it with verify-notifier

Preconditions:

- `verify-notifier doctor` reports `ok: true` for the active `SGPN_VERIFY_RUN_ID`.
- Baseline fixture `.agents/skills/verify/fixtures/baseline.json` is seeded (`2701660` has Steam price `5000` vs. Notion `Lowest Price` `6000`; `105600` has Steam price `1200` vs. Notion `Lowest Price` `600`; `251570` is new with no Notion `Lowest Price`).

- **Drive price drop and suppression.** Run `.agents/skills/verify/scripts/verify-notifier invoke --label price-drop-baseline`. Exit code is `0`.
- **Inspect Discord payload.** Run `.agents/skills/verify/scripts/verify-notifier discord`. Exactly 1 message was delivered containing `## The recommended video games to buy now are as follows:` and `- Title: **DRAGON QUEST III HD-2D Remake**  |  Current Price: **5000 (JPY)**  |  Lowest Price: **6000 (JPY)**`. Neither `Terraria` (current `1200` > lowest `600`) nor `7 Days to Die` (new row with `Lowest Price: null`) appears in the message.
- **Verify Notion lowest-price update.** Run `.agents/skills/verify/scripts/verify-notifier notion`. `page-dq3` now records both `Current Price.number = 5000` and `Lowest Price.number = 5000`, while the Discord alert preserved the prior lowest (`6000`).
- **Drive price-equal boundary.** Seed a scenario where an existing Notion row has `Lowest Price: 1200` and Steam returns `final_price: 120000`, then run `.agents/skills/verify/scripts/verify-notifier seed --file <equal-seed.json>` and `.agents/skills/verify/scripts/verify-notifier invoke --label price-equal`. Exit code is `0` and `verify-notifier discord` shows the game notified with `Current Price: **1200 (JPY)**` and `Lowest Price: **1200 (JPY)**`.
- **Drive 11-game chunking and alphabetical sort.** Seed a scenario with 11 existing Notion rows whose Steam prices are all `<= Lowest Price`, then run `.agents/skills/verify/scripts/verify-notifier seed --file <chunk-seed.json>` and `.agents/skills/verify/scripts/verify-notifier invoke --label price-chunk-11`. Exit code is `0`, `discord-messages.json` contains 2 messages (10 games in message 1 with header, 1 game in message 2), titles are sorted ascending, and every `rune_count` is `<= 2000`.
- **Confirm proof.** Inspect `/tmp/sgpn-verify-evidence/$SGPN_VERIFY_RUN_ID/price-drop-baseline/requests.json` and `discord-messages.json`. Confirm `POST /api/webhooks/dummy_discord_webhook_id/dummy_discord_webhook_token` returned `204` and `blocked_hosts` is `[]`.

## Gotchas

- The Discord message displays the prior recorded `Lowest Price` from Notion, while Notion is simultaneously updated to the new lower `Current Price`.
- Games with `Lowest Price: null` never trigger notifications even if they are on sale; the user must manually fill in `Lowest Price` in Notion first.
- Discord webhooks must return HTTP `204 No Content`; HTTP `200 OK` is treated as an error by the notifier.
- When no games qualify for notification, the Lambda makes zero Discord webhook calls and exits `0`.
