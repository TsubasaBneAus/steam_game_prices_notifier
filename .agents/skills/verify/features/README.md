# Steam Game Prices Notifier verification map

This directory is the maintained source for verifying the user-facing behavior of Steam Game Prices Notifier. Read this index before driving the app, then use the matching feature file as the recipe.

## Baseline preconditions

- Export `SGPN_VERIFY_RUN_ID="verify-$(date +%s)"` so concurrent runs do not share `/tmp/sgpn-verify-<run-id>` state or evidence paths.
- Run `.agents/skills/verify/scripts/verify-notifier launch` to compile the real `./cmd` binary, generate ephemeral TLS certificates, start the isolated local Lambda Runtime Interface + allowlisted HTTPS proxy daemon, and seed `.agents/skills/verify/fixtures/baseline.json`.
- Run `.agents/skills/verify/scripts/verify-notifier doctor` and require `ok: true` with matching `run_id`, `binary_sha256`, valid CA cert, and confirmed `403 Forbidden` egress blocking.
- Never drive a running Lambda instance or real Notion/Discord/Steam endpoint outside the isolated harness run.

## Driving conventions

- Start every recipe from a fresh seed (`verify-notifier seed --file ...`) unless its preconditions explicitly build on a prior step.
- Treat every command and JSON payload as literal.
- Invoke the real Lambda binary via `.agents/skills/verify/scripts/verify-notifier invoke --label <label>`.
- Inspect persisted external state using read-only commands (`verify-notifier notion`, `verify-notifier discord`, `verify-notifier requests`) in addition to the saved evidence files.
- Always run `.agents/skills/verify/scripts/verify-notifier cleanup` after completing or aborting a run; cleanup stops only the recorded daemon PID and preserves `/tmp/sgpn-verify-evidence/<run-id>/`.

## Proof and skip reporting

- Capture both the action (`summary.json`, `stdout.log`, `requests.json`) and resulting state (`notion-state.json`, `discord-messages.json`), not only exit code `0`.
- Confirm `blocked_hosts` in `requests.json` is empty for every run.
- Mutation proof includes a read-only second view via `verify-notifier notion` or `verify-notifier discord`.
- Error-path proof includes `--expect-exit 1` (or expected non-zero exit code) alongside captured logs and Discord webhook payloads.
- Report any unreachable path or missing precondition (for example missing `awscdk/node_modules`) with the exact attempted command and failure reason. Never weaken a journey to make it pass.

## Feature entry contract

Each feature file starts with an H1 title and one paragraph describing the user-visible behavior. It then uses exactly four H2 sections in this order:

1. `Sub-features` lists short IDs with one line for each behavior.
2. `How to get to it (user POV)` lists every user entry point.
3. `Driving it with <harness>` starts with `Preconditions:` and uses labeled bullets pairing each user action with an exact command and observable result.
4. `Gotchas` lists traps that can waste or invalidate a verification run.

Keep internal code symbols out of the map. Name only user entry points, commands, payloads, required state, and observable proof.

## Features

- [Wishlist sync](./wishlist-sync.md) covers creating, updating, and archiving Notion DB rows from a Steam wishlist, handling unpriced/TBA games, and paginating large Notion databases.
- [Price drop notification](./price-drop-notification.md) covers Discord alerts when current price is lower than or equal to recorded lowest price, alert suppression when lowest price is unset or higher, alphabetical ordering, and 10-game message chunking.
- [Error notification](./error-notification.md) covers Discord error alerts when upstream Steam or Notion APIs fail and fail-fast exit when required environment configuration is missing.
- [Lambda package and infra](./lambda-package-and-infra.md) covers building the `linux/arm64` Lambda `function.zip` artifact and validating the AWS CDK `NotifierStack` tests and snapshots.
