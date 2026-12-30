# MergeMind

AI pull request reviewer for GitHub, written in Go.

Status: foundation, job queue, GitHub App integration, review engine,
publishing and the product API. Pull requests are reviewed by the configured
AI provider (Gemini by default). Results are posted as a GitHub review with
inline comments and a "MergeMind" check, and a dashboard can log in with GitHub
to see and configure reviews.

## Run locally

Requires Go 1.27.4+, Docker, and Node.js 22+.

```sh
make up           # creates .env, starts Postgres and Redis
make migrate-up
make run-api      # http://localhost:9090
make run-worker   # in a second terminal
```

In another terminal, start the dashboard:

```sh
cd web
npm install
npm run dev       # http://localhost:5173
```

Set `DASHBOARD_ORIGIN=http://localhost:5173` in `.env`, configure the GitHub
OAuth callback as `http://localhost:9090/auth/github/callback`, then open
`http://localhost:5173`. The dashboard proxies API and authentication requests
to the local API server. Check the API with `curl localhost:9090/readyz`.
Run `make help` for backend commands.

If a port is taken, change it in `.env`. `POSTGRES_PORT` must match
`DATABASE_URL`, and `REDIS_PORT` must match `REDIS_ADDR`.

## Layout

| Path | Purpose |
|---|---|
| `cmd/api`, `cmd/worker`, `cmd/migrate` | Binaries |
| `internal/config` | Environment configuration, validated at startup |
| `internal/handlers`, `internal/middleware` | HTTP layer |
| `internal/models` | Database models |
| `internal/repository` | All database queries, scoped by tenant |
| `internal/queue` | Background tasks: outbox relay, sweeper, worker |
| `internal/github` | GitHub App client: JWT, installation tokens, webhook signatures |
| `internal/webhook` | Turns stored deliveries into database state and review runs |
| `internal/diff` | Parses patches and maps line numbers |
| `internal/llm` | Model clients, prices and cost |
| `internal/review` | Review engine: file selection, prompts, verification, findings, publishing |
| `internal/auth` | Dashboard sessions, OAuth state, and what each user can see |
| `web` | React + TypeScript dashboard UI |
| `api/openapi.yaml` | Product API specification |
| `internal/platform` | Postgres, Redis and logging setup |
| `migrations` | SQL migrations, embedded in `cmd/migrate` |

## Endpoints

| Path | Meaning |
|---|---|
| `GET /healthz` | The process is running |
| `GET /readyz` | Postgres and Redis are reachable; 503 if not |
| `POST /webhooks/github` | GitHub webhooks: 202 queued, 200 duplicate, 401 bad signature |
| `/auth/github/login`, `/auth/github/callback`, `/auth/logout` | Dashboard login with GitHub |
| `/api/v1/...` | Product API; see `api/openapi.yaml` and "Product API" below |

## GitHub App for development

1. Create an App under GitHub **Settings → Developer settings → GitHub Apps**.
   - Webhook URL: a channel from <https://smee.io>. Webhook secret: any random
     string, also set as `GITHUB_WEBHOOK_SECRET`.
   - Repository permissions: Metadata read, Contents read, Pull requests read
     and write, Checks read and write, Issues read and write (for reactions to
     commands).
   - Events: Installation, Installation repositories, Pull request, Issue
     comment, Pull request review comment. (Installation events are always
     sent; the others must be ticked.)
   - Set `GITHUB_APP_SLUG` to the App's URL name (the last part of its public
     page URL).
2. Generate a private key and set `GITHUB_APP_ID` and `GITHUB_PRIVATE_KEY_PATH`.
   For dashboard login, set `GITHUB_CLIENT_ID` and `GITHUB_CLIENT_SECRET` from
   this same App's **General** settings. Install the App on the GitHub accounts
   whose repositories should be available.
3. Forward webhooks to the API:
   `npx smee-client --url https://smee.io/CHANNEL --target http://localhost:9090/webhooks/github`
4. Install the App on a test repository and open a pull request. A
   "MergeMind" check appears, then a review with inline comments.

Redeliver an event from the App's **Advanced** tab to check that duplicates
are ignored.

If `/api/v1/me` reports that the access token must be authorized to a GitHub
App, sign out and log in again so GitHub issues a user token for this App.
Confirm the Client ID and secret are from the same App as `GITHUB_APP_ID` and
its private key. The App JWT is used for App endpoints; user installation
visibility uses the user token created during dashboard login.

## Webhook processing

The API checks the signature, stores the delivery and queues `webhook:process`
in one transaction, then replies. The worker applies each delivery in a
transaction that locks it, so a task that runs twice changes nothing.
`webhook_deliveries.status` records the outcome: `processed`, `ignored` (with
the reason in `error`) or `failed` (the payload could not be used).

A pull request is reviewed on `opened`, `reopened`, `synchronize` and
`ready_for_review` if it is open and not a draft, its repository is enabled,
and the installation is active. A new review supersedes the active one, and
closing or converting to draft supersedes it too.

## Reviews

A `review:run` task:

1. Claims the run with a lease, and checks the pull request is still open and
   at the same commit.
2. Lists the changed files: only those since the last reviewed commit when
   possible, the whole pull request otherwise. Lockfiles, vendored, generated
   and binary files, and paths in the repository's `ignore_paths`, are skipped.
3. Reserves the most the run can cost from the tenant's monthly budget, and
   skips the run if the budget cannot cover it.
4. Sends the diffs, with line numbers and small files' full content, to the
   model in batches. A second request checks each finding and drops the weak
   ones.
5. Keeps findings that pass the confidence and severity thresholds, can be
   placed on a diff line, and were not already posted. The most serious become
   inline comments, up to `max_comments`; the rest go in the summary.
6. Stores the findings and the cost, settles the budget, and queues
   `review:publish`.

Gemini is selected by default. Configure it in `.env` with
`LLM_PROVIDER=gemini`, `GEMINI_API_KEY`, and `GEMINI_MODEL=gemini-3.8-flash`.
The verification model defaults to the same model. `LLM_EFFORT` accepts
`low`, `medium`, or `high` for Gemini. Anthropic is available only when
explicitly selected with `LLM_PROVIDER=anthropic`. Groq is available with
`LLM_PROVIDER=groq`, `GROQ_API_KEY`, and `GROQ_MODEL`; the default Groq model
is `openai/gpt-oss-120b`. Its verification model defaults to `GROQ_MODEL`.
Groq uses strict JSON Schema output and accepts `low`, `medium`, or `high`
reasoning effort. Model rates are tracked in `internal/llm/pricing.go`.

A large pull request can need more time or quota than one attempt has. Finished
model responses are kept in `run_responses` until the run ends, so the next
attempt continues from there. When a provider's daily quota runs out, the run
waits for the reset the provider reports and then continues.

Gemini requests share a per-worker limiter: at most 3 requests per minute and
one in flight. `GEMINI_REQUESTS_PER_MINUTE` can lower that cap; the default
`GEMINI_REQUESTS_PER_DAY=20` can also be lowered when the Google project is
shared with other API usage. `GEMINI_MAX_RETRIES` controls bounded retries for
transient 429/5xx errors. Daily-quota errors defer reviews until Google's
midnight-Pacific reset, keeping those tasks in the queue.

## Publishing

`review:publish` posts one GitHub review per run, with the event `COMMENT`,
so MergeMind never approves or blocks a pull request:

- The most serious findings become inline comments, with a one-click
  suggestion when the model proposed a fix. The rest are listed in the review
  summary.
- A full review always posts, even when it finds nothing. An incremental
  review with nothing new posts nothing; only the check changes.
- If GitHub refuses an inline comment, for example because its line left the
  diff, the review is posted again with every finding in the summary.
- Each review carries a hidden marker, so a retried task finds the review it
  already posted instead of posting twice.

The "MergeMind" check shows in progress while the review runs. It ends as
`success` when nothing was found, `neutral` when something was, `skipped`,
`cancelled` (superseded) or `neutral` (failed) otherwise. It only fails if the
repository sets `fail_check_on`.

After publishing, the commit is recorded as reviewed, so the next push gets an
incremental review.

## Commands

Anyone with write access to the repository can comment:

| Comment | Effect |
|---|---|
| `@mergemind review` on the pull request | Reviews the whole pull request again (👀 confirms it) |
| `@mergemind ignore` in reply to a MergeMind comment | Stops that finding coming back in later reviews (👍 confirms it) |

Comments from bots and from people without write access are ignored.

Each model call is recorded in `llm_calls`, without prompt text. A run that is
superseded midway stops before its next model call.

Repository settings live in `repositories.settings` as JSON:

```json
{"ignore_paths": ["docs/generated/**"], "min_severity": "medium",
 "min_confidence": 0.7, "max_comments": 10, "instructions": "We use sqlc; do not flag raw SQL.",
 "fail_check_on": "none", "post_summary_when_clean": true}
```

`fail_check_on` (`none`, `critical`, `high`, `medium` or `low`) fails the
check when a finding at or above that severity is reported.

Prompts are in `internal/review/prompts.go`. Change `PromptVersion` whenever
a prompt or schema changes.

## Product API

The dashboard logs users in with the GitHub App's OAuth. GitHub decides what
each user can see: only installations and repositories their GitHub account
can access, and anything else answers 404.

| Endpoint | Needs |
|---|---|
| `GET /api/v1/me` | login |
| `GET /api/v1/repos`, `GET /api/v1/repos/{id}` | read access |
| `PATCH /api/v1/repos/{id}` (enable, settings) | admin or maintain |
| `GET /api/v1/repos/{id}/runs`, `GET /api/v1/runs/{id}` | read access |
| `POST /api/v1/repos/{id}/pulls/{number}/reviews` | push access |
| `GET /api/v1/installations/{id}/usage` | access to the installation |

Sessions live in Redis for 8 hours; the browser holds only an `HttpOnly`
cookie, and the GitHub token is encrypted. Requests that change data must
come from `DASHBOARD_ORIGIN`. Settings changes and review requests are
recorded in `audit_log`.

To set up login on the development App: in the App settings, note the Client
ID, generate a client secret, and add the callback URL
`{PUBLIC_URL}/auth/github/callback`. Fill in the dashboard variables in
`.env`, start the dashboard with `npm run dev` from `web/`, then open the
dashboard origin (by default `http://localhost:5173`).

For a separate static deployment, run `npm run build` in `web/` and serve
`web/dist`. Set `VITE_API_BASE_URL` to the API's public URL at build time and
set the API's `DASHBOARD_ORIGIN` to the static site's exact origin. Serve the
UI and API on the same site (for example, sibling subdomains) or proxy the API
under the UI's origin so the session cookie is sent. The API must be reachable
over HTTPS and allow that origin.

## Repository settings file

A `.mergemind.yml` on a repository's base branch overrides the dashboard
settings, setting by setting. It is read from the base commit of each pull
request, never from the pull request itself, so a pull request cannot change
the rules it is reviewed by.

```yaml
ignore_paths:
  - docs/generated/**
min_severity: medium
max_comments: 5
instructions: We use sqlc; do not flag raw SQL.
```

An invalid file is ignored, and the review summary says why. Turning reviews
on or off is only possible in the dashboard, so admins always keep that
switch. `GET /api/v1/repos/{id}` shows where each setting comes from.

## Configuration

See `.env.example`. A `.env` file is read only when `APP_ENV=development`, and
never overrides variables that are already set.

## Background tasks

Call `queue.Enqueue` with the transaction store of the change that causes the
task. The task is saved in Postgres with that change, relayed to Redis, and
marked complete in Postgres when its handler succeeds. Tasks that Redis loses are
sent again, so **handlers must be idempotent**.

## Tests

`make check` runs the fast tests. `make test-integration` also runs tests against
disposable Postgres and Redis containers, and needs Docker.

## Migrations

Add `NNNNNN_name.up.sql` and a matching `.down.sql` to `migrations/`. Schema
changes are made only through migrations; GORM AutoMigrate is not used.
