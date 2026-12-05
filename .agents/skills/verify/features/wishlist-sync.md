# Wishlist sync

Wishlist sync fetches the user's Steam wishlist and store details, inserts newly wishlisted games into the Notion database, updates existing rows with current prices and release dates, and archives rows removed from the Steam wishlist.

## Sub-features

- `wishlist-insert` adds Steam wishlist games missing from Notion with `Lowest Price` set to `null`.
- `wishlist-update` refreshes `Title`, `Current Price`, and `Release Date` on existing Notion rows.
- `wishlist-archive` moves Notion rows no longer in the Steam wishlist into trash (`in_trash: true`).
- `wishlist-unpriced-and-tba` handles free/unreleased games without `price_overview` and `"To be announced"` or year-only release dates by storing `null` for prices and dates.
- `wishlist-pagination` reads all Notion database pages across `next_cursor` boundaries before deciding inserts, updates, or archives.

## How to get to it (user POV)

- Wait for the daily Amazon EventBridge schedule (`cron(0 9 * * ? *)`, 18:00 JST) to invoke `steam-game-prices-notifier-lambda`.
- Trigger `steam-game-prices-notifier-lambda` manually from the AWS Lambda Console (`Test` button) or AWS CLI (`aws lambda invoke`).

## Driving it with verify-notifier

Preconditions:

- `verify-notifier doctor` reports `ok: true` for the active `SGPN_VERIFY_RUN_ID`.
- Baseline fixture `.agents/skills/verify/fixtures/baseline.json` is seeded (Steam wishlist `[2701660, 105600, 251570]`; Notion DB rows `page-dq3` for `2701660`, `page-terraria` for `105600`, `page-removed` for `999999`).

- **Run baseline sync.** Invoke the Lambda binary with the scheduled event. Run `.agents/skills/verify/scripts/verify-notifier invoke --label wishlist-baseline`. Exit code is `0` and `summary.json` reports `"outcome": "succeeded"`.
- **Verify insert, update, and archive.** Query the Notion stand-in read-only. Run `.agents/skills/verify/scripts/verify-notifier notion`. `active_pages` contains 3 items: `251570` (`7 Days to Die`) newly created with `Current Price.number = 4500`, `Lowest Price.number = null`, and `Release Date.date.start = "2024-07-25"`; `page-dq3` updated to `Current Price.number = 5000` and `Lowest Price.number = 5000`; `page-terraria` unchanged at `Current Price.number = 1200` and `Lowest Price.number = 600`. `archived_pages` contains `page-removed` (`999999`) with `in_trash: true`.
- **Drive unpriced and TBA games.** Seed a scenario with one Steam item having `final_price: null` and `release_date: "To be announced"` and one existing Notion row matching that App ID, then run `.agents/skills/verify/scripts/verify-notifier seed --file <unpriced-seed.json>` followed by `.agents/skills/verify/scripts/verify-notifier invoke --label wishlist-unpriced`. Exit code is `0`, `notion-state.json` stores `Current Price.number = null`, `Lowest Price.number = null`, and `Release Date.date = null`, and no Discord message is sent.
- **Drive Notion pagination.** Seed a scenario with `"notion_page_size": 1` and 3 existing Notion pages, then run `.agents/skills/verify/scripts/verify-notifier seed --file <paged-seed.json>` and `.agents/skills/verify/scripts/verify-notifier invoke --label wishlist-paged`. Exit code is `0` and `requests.json` shows multiple `POST /v1/databases/dummy_notion_database_id/query` requests before page updates or archives occur.
- **Confirm proof.** Inspect `/tmp/sgpn-verify-evidence/$SGPN_VERIFY_RUN_ID/wishlist-baseline/requests.json` and `notion-state.json`. Confirm `blocked_hosts` is `[]` and every Steam/Notion operation returned `200`.

## Gotchas

- Newly inserted games always start with `Lowest Price` set to `null` until the user populates a target lowest price in Notion; a new game never triggers a price-drop alert on its first sync.
- Steam Store `price_overview.final` is multiplied by `100` for JPY (e.g., `450000` becomes `4500` in Notion).
- Unparseable release dates such as `"To be announced"` or `"2025"` log a warning and write `Release Date.date = null` rather than failing the sync.
- Each Steam store detail call is rate-limited at 5 req/s and Notion writes at 3 req/s; large seeded wishlists take proportionally longer.
