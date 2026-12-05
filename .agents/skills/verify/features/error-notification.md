# Error notification

Error notification sends a failure summary to the Discord webhook and exits with status `1` when Steam or Notion operations fail during a run, and fails fast with status `1` when required configuration environment variables are missing.

## Sub-features

- `error-upstream-alert` posts `## An error occurred:\n- <error>` to Discord when Steam or Notion returns a non-200 response, then exits `1`.
- `error-missing-env` exits `1` during startup when any required environment variable is empty or unset, logging a JSON error to stdout without contacting external APIs.

## How to get to it (user POV)

- Observe an automated daily run or manual Lambda `Test` invocation failing in AWS Lambda / CloudWatch Logs and posting an error message to the configured Discord channel.

## Driving it with verify-notifier

Preconditions:

- `verify-notifier doctor` reports `ok: true` for the active `SGPN_VERIFY_RUN_ID`.
- Required environment variables are `STEAM_USER_ID`, `NOTION_API_KEY`, `NOTION_DATABASE_ID`, `DISCORD_WEBHOOK_ID`, and `DISCORD_WEBHOOK_TOKEN`.

- **Drive missing configuration failure.** Run `.agents/skills/verify/scripts/verify-notifier invoke --label error-missing-env --unset STEAM_USER_ID --expect-exit 1`. Exit code of `bootstrap` is `1` (`invoke` exits `0` because `--expect-exit 1` matches).
- **Verify fail-fast behavior.** Inspect `/tmp/sgpn-verify-evidence/$SGPN_VERIFY_RUN_ID/error-missing-env/stdout.log`, `requests.json`, and `discord-messages.json`. `stdout.log` contains `"failed to initialize the application"`, `requests` is `[]`, and `messages` is `[]`.
- **Drive upstream API failure.** Seed a scenario with `"faults": {"steam_wishlist": 500}` (based on `.agents/skills/verify/fixtures/baseline.json`) using `.agents/skills/verify/scripts/verify-notifier seed --file <fault-seed.json>`, then run `.agents/skills/verify/scripts/verify-notifier invoke --label error-steam-500 --expect-exit 1`. Exit code of `bootstrap` is `1`.
- **Verify Discord error alert.** Run `.agents/skills/verify/scripts/verify-notifier discord` and `.agents/skills/verify/scripts/verify-notifier requests`. Discord received 1 message starting with `## An error occurred:\n- unexpected status code`, `requests.json` shows `GET /IWishlistService/GetWishlist/v1/` returned `500` followed by `POST /api/webhooks/dummy_discord_webhook_id/dummy_discord_webhook_token` returning `204`, and `blocked_hosts` is `[]`.
- **Confirm proof.** Inspect `/tmp/sgpn-verify-evidence/$SGPN_VERIFY_RUN_ID/error-steam-500/summary.json`, `stdout.log`, and `discord-messages.json`.

## Gotchas

- Startup configuration errors happen before `ErrorNotifier` is constructed, so missing `STEAM_USER_ID` or `NOTION_*` variables log to stdout and exit `1` without sending a Discord error message.
- On runtime errors, `bootstrap` calls `os.Exit(1)` directly instead of returning an error payload to the Lambda Runtime Interface; assert the process exit code (`--expect-exit 1`), not `/rie/wait` response status.
- Re-seed `.agents/skills/verify/fixtures/baseline.json` after testing `"faults"` so subsequent feature runs do not inherit injected HTTP 500 responses.
