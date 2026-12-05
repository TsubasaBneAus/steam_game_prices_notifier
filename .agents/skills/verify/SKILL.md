---
name: verify
description: Launch, drive, and capture proof from the real Steam Game Prices Notifier Lambda binary (AWS Lambda Runtime API + EventBridge-triggered Steam/Notion/Discord sync) and its AWS CDK/package surface. Use when verifying wishlist sync, price-drop notifications, error alerts, or Lambda/CDK packaging end to end.
---

# Verify Steam Game Prices Notifier

Steam Game Prices Notifier is a headless AWS Lambda Go binary (`./cmd`, built with `-tags lambda.norpc` as `bootstrap`) triggered daily by EventBridge (`cron(0 9 * * ? *)`, 18:00 JST). It reads a Steam wishlist and game prices, synchronizes rows in a Notion database, and posts price-drop or error notifications to a Discord webhook. Secondary surface: `./build.sh` packaging (`function.zip`) and `awscdk/` CDK infrastructure (`NotifierStack`).

Read [features/README.md](./features/README.md) before driving a feature so you cover every mapped entry point and precondition.

## Surface & Isolation

- **Primary surface:** Real compiled `bootstrap` Lambda binary driven over the AWS Lambda Runtime Interface API (`AWS_LAMBDA_RUNTIME_API`) with outbound HTTPS routed through an allowlisted local TLS proxy (`HTTPS_PROXY` + `SSL_CERT_FILE`) backed by stateful Steam, Notion, and Discord API stand-ins.
- **Secondary surface:** Build script `./build.sh` (`linux/arm64` `function.zip`) and `awscdk/` Jest assertions and CloudFormation template snapshots.
- **Concurrency & isolation:** Each run uses a distinct `SGPN_VERIFY_RUN_ID` (or `--run-id <id>`), binding ephemeral `127.0.0.1:0` ports for the Control API, Lambda RIE, and HTTPS CONNECT proxy, and storing runtime state in `/tmp/sgpn-verify-<run-id>`. `launch` refuses to overwrite an already-running instance with the same run ID. Do not point a run at production `.env` credentials or live third-party endpoints.

## Launch

Start a disposable verification instance from a clean state:

```bash
export SGPN_VERIFY_RUN_ID="verify-$(date +%s)"
.agents/skills/verify/scripts/verify-notifier launch
```

What `launch` does:

1. Compiles the real binary from `./cmd` (`go build -tags lambda.norpc -o /tmp/sgpn-verify-$SGPN_VERIFY_RUN_ID/bootstrap ./cmd`).
2. Generates an ephemeral ECDSA P-256 CA (`ca.pem`) and leaf certificate (`leaf.pem`, `leaf-key.pem`) covering `api.steampowered.com`, `store.steampowered.com`, `api.notion.com`, and `discord.com`.
3. Starts the detached daemon (`serve`), writes `/tmp/sgpn-verify-$SGPN_VERIFY_RUN_ID/harness.pid` and `state.json`, and polls `GET /healthz` until `200 OK`.
4. Seeds `.agents/skills/verify/fixtures/baseline.json` into in-memory Steam/Notion state (override with `--seed <path>`).

Ready means `launch` returns JSON containing `run_id`, `pid`, `ctrl_addr`, `rie_addr`, `proxy_addr`, `git_rev`, and `binary_sha256`, and `doctor` exits `0`.

## Doctor

Run this read-only health check before driving features or whenever behavior looks unexpected:

```bash
.agents/skills/verify/scripts/verify-notifier doctor
```

`doctor` verifies without mutating scenario state:

- `state.json` and `harness.pid` exist and the recorded PID is alive.
- `GET /healthz` returns `200 OK` with matching `run_id` and `binary_sha256`.
- The `bootstrap` binary on disk matches the SHA-256 recorded at launch.
- `ca.pem` parses as a valid X.509 certificate.
- Sending `CONNECT example.invalid:443` with `X-Doctor-Probe: 1` to `proxy_addr` returns `403 Forbidden`, proving non-allowlisted outbound traffic is blocked.

## Drive

All commands read `SGPN_VERIFY_RUN_ID` (or pass `--run-id <id>`):

```bash
# Replace in-memory Steam/Notion/Discord scenario and clear prior request logs
.agents/skills/verify/scripts/verify-notifier seed --file <scenario.json>

# Enqueue a Lambda event, run the real bootstrap binary once, and capture evidence
.agents/skills/verify/scripts/verify-notifier invoke --label <label>

# Optional overrides on invoke:
#   --event '<json>'        Custom EventBridge JSON event
#   --env KEY=VAL           Override environment variable (repeatable)
#   --unset KEY             Remove required environment variable (repeatable)
#   --expect-exit <int>     Expected process exit code (default 0)
#   --timeout-ms <int>      Invocation wait timeout (default 60000)

# Read-only second views of persisted state and wire traffic
.agents/skills/verify/scripts/verify-notifier notion
.agents/skills/verify/scripts/verify-notifier discord
.agents/skills/verify/scripts/verify-notifier requests
.agents/skills/verify/scripts/verify-notifier state
```

Drive specific user-facing journeys using the recipes in `.agents/skills/verify/features/`:

- [Wishlist sync](./features/wishlist-sync.md)
- [Price drop notification](./features/price-drop-notification.md)
- [Error notification](./features/error-notification.md)
- [Lambda package and infra](./features/lambda-package-and-infra.md)

## Evidence

Proof artifacts are written outside the scratch run directory at:

`/tmp/sgpn-verify-evidence/<run-id>/<label>/`

Each `invoke` writes six files:

- `summary.json`: run ID, label, request ID, git revision, binary SHA-256, outcome, exit code, and RIE status.
- `stdout.log` and `stderr.log`: structured JSON `slog` output and process stderr from the real `bootstrap` binary.
- `requests.json`: ordered Steam/Notion/Discord HTTP requests observed by the proxy plus any `blocked_hosts`.
- `notion-state.json`: active and archived (`in_trash: true`) Notion database pages after the run.
- `discord-messages.json`: captured Discord webhook payloads (`content`, `rune_count`, `webhook_id`).

Proof standards:

- Exercise the real `bootstrap` binary via `verify-notifier invoke` (not unit tests or internal setters).
- Capture both the action (`requests.json`, `stdout.log`) and resulting external state (`notion-state.json`, `discord-messages.json`) plus a read-only second view (`verify-notifier notion`, `verify-notifier discord`).
- Confirm `blocked_hosts` in `requests.json` is empty so no unexpected external hosts were contacted.
- For error paths, assert both the non-zero exit code (`--expect-exit 1`) and any Discord error webhook or log entry.

## Cleanup

Tear down the daemon and scratch directory after every run (including failed runs):

```bash
.agents/skills/verify/scripts/verify-notifier cleanup
```

`cleanup` sends `POST /shutdown` to `ctrl_addr`, terminates only the PID recorded in `/tmp/sgpn-verify-$SGPN_VERIFY_RUN_ID/harness.pid` (never killing by process name), and removes `/tmp/sgpn-verify-$SGPN_VERIFY_RUN_ID`. It never removes `/tmp/sgpn-verify-evidence/<run-id>/`, so proof artifacts survive teardown.

## Helpers

- [scripts/verify-notifier](./scripts/verify-notifier): Executable bash wrapper that builds `harness.go` into `/tmp/sgpn-verify-harness-<sha>` (keeping the repo clean) and forwards subcommands. Invoke as `.agents/skills/verify/scripts/verify-notifier <subcommand> [flags]`.
- [scripts/harness.go](./scripts/harness.go): Standalone Go stdlib daemon and CLI providing the Lambda RIE server, allowlisted HTTPS CONNECT proxy, stateful Steam/Notion/Discord API fakes, Control HTTP API, `doctor`, `seed`, `invoke`, read-only state queries, and `cleanup`.
- [fixtures/baseline.json](./fixtures/baseline.json): Default seed scenario containing 3 Steam wishlist items (`2701660`, `105600`, `251570`) and 3 Notion pages (`page-dq3` ready for a price-drop alert, `page-terraria` above lowest price, `page-removed` ready to be archived).

## Stand-in vs. Production Target

The local harness exercises the real compiled Go binary and real TLS/HTTP client stack, with these stand-in boundaries that remain unverified until run against real AWS and live third-party APIs:

1. **Runtime container:** Local Linux host running `bootstrap` compiled for the host `GOARCH` (`go build -tags lambda.norpc`) instead of AWS Lambda `provided.al2023` (`linux/arm64`) triggered by Amazon EventBridge (`cron(0 9 * * ? *)`).
2. **TLS & proxy routing:** `HTTPS_PROXY` + `SSL_CERT_FILE` routes outbound `net/http` calls to an ephemeral local CA and proxy; production calls direct HTTPS endpoints with system root CAs.
3. **External API behavior:** Local stateful fakes implement the Steam (`IWishlistService/GetWishlist/v1`, `/api/appdetails/`), Notion (`/v1/databases/{id}/query`, `/v1/pages`, `/v1/pages/{id}`), and Discord (`/api/webhooks/{id}/{token}`) contracts as consumed by the repository; real Steam Store rate limits, unofficial API schema changes, Notion database property IDs/permissions, and Discord rate-limit headers are not tested locally.
4. **IAM & Secrets:** Dummy environment variables stand in for `.env` / Lambda environment configuration, IAM execution role permissions, CloudWatch Logs delivery, and GitHub OIDC Lambda code updates.
