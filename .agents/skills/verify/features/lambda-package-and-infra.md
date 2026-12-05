# Lambda package and infra

Lambda package and infra builds the deployment zip archive (`function.zip`) containing the `linux/arm64` `bootstrap` executable and validates the AWS CDK `NotifierStack` CloudFormation assertions and snapshot.

## Sub-features

- `package-lambda-zip` cross-compiles `./cmd` for `linux/arm64` with `-tags lambda.norpc` and packages `bootstrap` inside `function.zip`.
- `cdk-stack-tests` verifies `NotifierStack` CloudWatch LogGroup, `provided.al2023` ARM64 Lambda function, EventBridge daily schedule, GitHub OIDC provider, and IAM deployment role via Jest assertions and template snapshot.

## How to get to it (user POV)

- Run `./build.sh` from the repository root before deploying or synthesizing CDK stacks.
- Run `npm test` inside `awscdk/` locally or via GitHub Actions CI.

## Driving it with verify-notifier

Preconditions:

- `go` and `zip` are installed on `PATH`.
- `awscdk/node_modules` is installed (`cd awscdk && npm ci` if missing).
- Save temporary evidence under `/tmp/sgpn-verify-evidence/$SGPN_VERIFY_RUN_ID/package-infra/` and remove `function.zip` afterward if the working tree should stay clean.

- **Build Lambda deployment package.** Run `./build.sh` from the repository root, then inspect the archive with `unzip -l function.zip` and `file` or `go version -m` (or extract to `/tmp/sgpn-verify-evidence/$SGPN_VERIFY_RUN_ID/package-infra/`). `function.zip` contains a single `bootstrap` ELF `aarch64` executable and no stray `bootstrap` file remains in the repository root.
- **Run AWS CDK unit and snapshot tests.** Run `(cd awscdk && npm test -- --watchAll=false)` and redirect output to `/tmp/sgpn-verify-evidence/$SGPN_VERIFY_RUN_ID/package-infra/cdk-test.log`. All Jest suites (`notifier-stack.test.ts` and `snapshot.test.ts`) exit `0`.
- **Clean up temporary build artifact.** Delete `function.zip` from the repository root (`rm -f function.zip`) if created solely for verification, while retaining `/tmp/sgpn-verify-evidence/$SGPN_VERIFY_RUN_ID/package-infra/`.

## Gotchas

- `NotifierStack` calls `Code.fromAsset("../function.zip")`; running `awscdk` tests without first running `./build.sh` fails because `function.zip` does not exist at the repository root.
- On a fresh checkout without `awscdk/node_modules`, `cd awscdk && npm test` fails until `npm ci` runs; report the missing dependency rather than bypassing the CDK test suite.
- `function.zip` is listed in `.gitignore`, so verify `git status` after cleanup, and remove `function.zip` if you do not intend to deploy.
