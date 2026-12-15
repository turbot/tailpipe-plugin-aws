# Threat model

This file names what the Tailpipe AWS plugin protects, who can reach its inputs from outside, and the control that holds each boundary, so a review or an audit can check a change against it instead of rebuilding it from the code. Where a control is not in place yet, the row says so and names the issue that tracks it. Update this file in the same change that moves a boundary.

## What the plugin is

A Tailpipe plugin: a local process that Tailpipe starts on the collecting user's machine. It reads AWS logs from an S3 bucket (`aws_s3_bucket` source) or a CloudWatch log group (`aws_cloudwatch_log_group` source), parses them into table rows and hands the rows to Tailpipe, which writes them to the local database. It runs with the user's own privileges and exposes no network listener.

## Assets

| Asset | Where it lives | Why it matters |
| --- | --- | --- |
| The collecting user's AWS credentials | The connection (`profile`, `access_key`, `secret_key`, `session_token`), the shared AWS config and credentials files, and the standard AWS environment variables, all read in `config/aws_connection.go` | They can read every bucket and log group the user can, and whatever else the user's role allows. |
| The local filesystem | The plugin's temp folder for downloaded artifacts, the collection state file, and everything else the user can write | The plugin writes files named by remote data. A write outside its own folder changes the user's machine. |
| The tailpipe database and collected rows | Written by Tailpipe from the rows this plugin returns | Rows are what the user later queries and alerts on. Wrong rows are wrong evidence. |
| The release secrets | The repository's Actions secrets (`RELEASE_APP_PRIVATE_KEY`, `SHIPYARD_SLACK_BOT_TOKEN`, `SHIPYARD_ORG_TOKEN`, `WEB_BUILDS_APP_PRIVATE_KEY`) | They can publish a release of a plugin that runs on users' machines. |

## Who can reach the plugin from outside

The log content is written by AWS services, but the bucket or log group it sits in is written by any principal with write access to it. The plugin treats everything it reads from there as written by an attacker.

| Input | Who can write it | Where it is read |
| --- | --- | --- |
| S3 object keys | Any principal that can write to the collected bucket | `sources/s3_bucket`: listed with `ListObjectsV2`, matched against the `file_layout` grok pattern, used as the key of `GetObject` and as part of a local file path |
| S3 object contents | The same | Downloaded to the temp folder, then parsed by the table's extractor (JSON for CloudTrail, GuardDuty, Security Hub and WAF (the WAF table parses in its mapper); log lines for ALB, CLB, NLB and S3 server access logs; gzipped CSV for cost reports) |
| CloudWatch log events and stream names | Any principal that can write to the collected log group | `sources/cloudwatch_log_group`: read with the connection's credentials, used as row data and as keys in the collection state |
| Log JSON | Whoever wrote the object or event | `tables/*/..._extractor.go` and `..._mapper.go`, through `encoding/json` |
| VPC flow log text | Whoever wrote the object or event | `tables/vpc_flow_log`: object text is split on whitespace and keyed by the header line or the configured format; CloudWatch events go through the table's own mapper |
| Connection settings | The user, in their Tailpipe config files and environment | `config/aws_connection.go`. This is trusted input, but it picks the endpoint every credential is sent to. |

The plugin has no other remote input. It calls S3 and CloudWatch Logs through the AWS SDK. The SDK's credential chain may also call STS, SSO or the instance metadata service, depending on the user's profile.

## Boundaries and their controls

| Boundary | Control | State |
| --- | --- | --- |
| S3 object key to a local file path | Every download is meant to land inside the collection temp folder, whatever the key. | **Not held.** `DownloadArtifact` joins the key to the temp folder with `path.Join` and creates the file with no check that the result is still inside it, so a key with `..` segments can resolve outside it. The only thing in the way is the `file_layout` match, which a permissive layout does not stop. Tracked in #341. |
| Hostile log content | Content is only decoded, never executed or evaluated: into typed structs or maps with `encoding/json` and `encoding/csv`, and split with `strings.Fields`. A CloudTrail or flow-log object that fails to decode is returned as an error for the whole object. | In place for decoding. The plugin sets no cap on the size of an object or an event it reads, so a writer of the bucket can make a collection slow or large. |
| Requests sent with the connection's credentials | Each client is built from the connection (`GetClientConfiguration`), so every request carries that connection's own profile or keys. | **Not held when an endpoint is set**, by `endpoint_url` or by the `AWS_ENDPOINT_URL` environment variable alone. That branch loads a second default config without the connection's profile or credentials, so a connection with its own profile can sign requests with the machine's default credentials instead. Tracked in #342. |
| Where credentials are sent | The endpoint is whatever the user's connection or `AWS_ENDPOINT_URL` says. The plugin does not choose or rewrite it. | In place for the case where the user sets nothing: the SDK resolves the real AWS endpoints. A user who sets `endpoint_url` or `AWS_ENDPOINT_URL` sends their credentials there by choice. |
| Secrets in logs | The plugin's own log lines carry bucket names, object keys and errors, and none carries the connection's keys or tokens. | In place today. A new log line must keep it so. |
| The collection state file | Written by the SDK at a path Tailpipe gives the plugin. The plugin sets stream names inside the file as JSON map keys but never as part of a path. | In place. |
| Release secrets | Each is passed only by `shipyard-release.yml`, to `turbot/shipyard-workflows`' `router.yml`. The workflow's `if` gates by trigger: a `push` or `workflow_dispatch` runs only for a person, or for one of three named bots (including `github-actions[bot]`), and is refused when a bot re-runs it on another actor's behalf; the three named bots can start a run as themselves. A `pull_request` into `main` or `main-*` and a `pull_request_review` on a PR into them are gated by the base branch alone, with no actor check. GitHub passes no secrets to a pull request opened from a fork, but a same-repo branch gets them. | **Partly held.** The actor gate covers only push and dispatch. Anyone who can open a PR from a branch in this repo, or review one, starts a run that is passed all four secrets, and a `workflow_dispatch` from a workflow's own `GITHUB_TOKEN` (`github-actions[bot]`) is allowed. What the called workflow does with the secrets is decided in `turbot/shipyard-workflows`, pinned to the moving tag `@v0`, not to a commit. The file is generated ("identical in every repo. Do not edit"), so a change belongs in that repo. |
| Workflows that run PR code | `test-pr.yml` and `test-candidate.yml` run with `contents: read` and no secret. `registry-publish.yml` runs only on a `v*` tag, with `packages: write` and no secret, and calls a shared workflow pinned to a commit. Third-party actions in these files are pinned to a commit. | In place. |
| `shipyard-pr.yml` | Runs on `pull_request_target`, `workflow_dispatch` and any PR comment that starts with `/`, with `contents: read` and write scopes on pull requests, issues, statuses and actions, plus `id-token: write`, and no secret from this repo. The `actions: write` scope can start other workflows, such as a dispatch of `shipyard-release.yml`. It must never check out and run code from the pull request. | Its body lives in `turbot/shipyard-workflows` (`@v0`), so this repo cannot show that it does not. A change to the shared workflow is a change to this boundary. |

## Known gaps

- S3 downloads can leave the temp folder (#341).
- A connection with an endpoint set, by `endpoint_url` or `AWS_ENDPOINT_URL`, loses its own profile and credentials (#342).
- No limit on the size of an object or a log event the plugin reads.

## Out of scope

- The security of Tailpipe itself, its database and its other plugins.
- The AWS account's own access controls: who may write to the collected bucket or log group, and what the user's role may read. The plugin assumes any such writer is hostile and does not need them to be trusted.
- Attacks that need the user's own machine or shell: they already hold everything the plugin does.

## Keeping this current

A change that adds a source, a parser, a file the plugin writes, a call to a new service, a new setting that picks an endpoint or a credential, or a workflow that takes a secret, adds or edits a row above. The security audit re-checks this file against the code each time it runs.
