# GitLens

A Go-based web application for monitoring and visualizing GitHub repository activity across multiple repositories at a glance. Tracks commits, releases, workflow status, and DORA metrics.

## Features

- **Multi-repo dashboard** — View commits, releases, CI status, and pull requests for all your GitHub repos in one place
- **Multi-repo workflow dispatch** — Trigger a GitHub Actions workflow (for example Renovate) across selected repositories with optional ref and inputs
- **Pull request management** — View open PRs, merge individually or merge all with one click
- **Release status tracking** — See whether the latest release's CI passed or failed
- **Automated syncing** — Per-user configurable sync intervals (1 min to 24 hours)
- **DORA metrics** — Commit type breakdown (feat/fix/docs/chore), workflow pass rate, lead time, release frequency
- **GitHub webhook** — Real-time updates on push events and workflow failures
- **WebSocket live updates** — Repo cards refresh automatically when data changes
- **Push notifications** — Real-time browser notifications and Android (FCM) pushes for new releases, merged PRs, and workflow failures, with per-user and global switches (see [docs/notifications.md](docs/notifications.md))
- **GitHub OAuth** — Secure authentication via GitHub
- **Forgejo support** — Connect your Forgejo/Gitea instance as an additional provider alongside GitHub

## Architecture

```
Browser (HTMX + WebSocket)
    |
Gin HTTP Server (:6270)
    |
    +-- Auth routes      --> GitHub + Forgejo OAuth
    +-- Dashboard routes --> HTML + HTMX partials
    +-- Settings routes  --> HTML forms
    +-- Webhook route    --> GitHub push events
    +-- WebSocket route  --> Real-time updates
    |
internal/github.Client    --> GitHub REST API v3
internal/forgejo.Client   --> Forgejo/Gitea REST API v1
    |
internal/sync.Syncer      --> Periodic + on-demand sync
    |
ent.Client (ORM)       --> SQLite
```

## Prerequisites

- Go 1.26+
- Node.js 24+ (for TypeScript compilation)
- C compiler (for CGO SQLite driver)
- A [GitHub OAuth App](https://github.com/settings/developers) (optional if using Forgejo only)
- A Forgejo/Gitea instance with OAuth2 application (optional if using GitHub only)

## Setup

### 1. Register a GitHub OAuth App

Go to https://github.com/settings/developers and create a new OAuth App:

| Field | Value |
|---|---|
| **Application name** | `GitLens (dev)` (or any name you like) |
| **Homepage URL** | `http://localhost:6270` |
| **Authorization callback URL** | `http://localhost:6270/auth/github/callback` |

After creation, you will receive a **Client ID** and a **Client Secret**. Save these — you'll need them in the next step.

> **For production:** Replace `localhost:6270` with your actual domain in all URLs above, and set `GITHUB_REDIRECT_URL` accordingly.

### 2. Configure environment variables

Copy the example env file and fill in your credentials:

```bash
cp .env.example .env
```

Edit `.env` and set at minimum:

```env
GITHUB_CLIENT_ID=your_client_id_here
GITHUB_CLIENT_SECRET=your_client_secret_here
```

For local development the defaults for `PORT`, `DB_PATH`, and `GITHUB_REDIRECT_URL` are fine. See the [configuration table](#configuration) below for all options.

### (Optional) Register a Forgejo OAuth2 Application

In your Forgejo instance, go to Settings → Applications → OAuth2 Applications and create a new application:

| Field | Value |
|---|---|
| **Application name** | `GitLens` |
| **Redirect URI** | `http://localhost:6270/auth/forgejo/callback` |

After creation, note the **Client ID** and **Client Secret**. Set these as `FORGEJO_CLIENT_ID` and `FORGEJO_CLIENT_SECRET` in your environment.

> For production: Set `FORGEJO_REDIRECT_URL` to your deployed callback URL and `FORGEJO_DEFAULT_URL` to your Forgejo instance base URL (e.g. `https://codeberg.org`) so users don't have to type it on every login.

### 3. Install dependencies

```bash
task install
```

This runs `go mod download`, `npm ci`, installs Playwright browsers, and compiles TypeScript.

### 4. Run

```bash
task run
```

Open http://localhost:6270 and log in with GitHub.

## Configuration

All configuration is done via environment variables. For local development, place them in a `.env` file (see `.env.example`).

| Environment Variable | Default | Description |
|---|---|---|
| `APP_URL` | — | Public base URL of this instance (e.g. `https://gitlens.example.com`). Used for GitHub webhook auto-registration and Forgejo OAuth defaults; falls back to the origin of `GITHUB_REDIRECT_URL` / `OIDC_REDIRECT_URL` for webhooks. |
| `PORT` | `6270` | HTTP listen port |
| `DB_PATH` | `gitlens.db` | SQLite database path |
| `GITHUB_CLIENT_ID` | — | GitHub OAuth App client ID **(required)** |
| `GITHUB_CLIENT_SECRET` | — | GitHub OAuth App client secret **(required)** |
| `GITHUB_REDIRECT_URL` | `http://localhost:6270/auth/github/callback` | OAuth callback URL (must match your OAuth App settings) |
| `GITHUB_WEBHOOK_SECRET` | — | HMAC-SHA256 secret for webhook payload verification |
| `FORGEJO_CLIENT_ID` | — | Forgejo OAuth2 application client ID (optional) |
| `FORGEJO_CLIENT_SECRET` | — | Forgejo OAuth2 application client secret (required if FORGEJO_CLIENT_ID set) |
| `FORGEJO_REDIRECT_URL` | `<APP_URL>/auth/forgejo/callback` | Forgejo OAuth callback URL |
| `FORGEJO_DEFAULT_URL` | — | Default Forgejo instance base URL (e.g. `https://codeberg.org`). If set, users skip the instance URL prompt on login. |
| `DEPLOY_TARGETS` | — | JSON array of deploy targets for release-triggered Docker updates (see [docs/deploy-targets.md](docs/deploy-targets.md)) |
| `DEPLOY_TARGETS_FILE` | — | Path to JSON file containing deploy targets (alternative to DEPLOY_TARGETS) |
| `DEPLOY_BACKEND` | `api` | Deploy backend: `api` (docker pull + recreate) or `compose` (docker compose pull + up) |
| `DEPLOY_ALLOW_PRERELEASE` | `false` | Set to `true` to allow prerelease GitHub releases to trigger deploys |
| `GOTIFY_URL` | — | Gotify server base URL (required for deploy notifications) |
| `GOTIFY_TOKEN` | — | Gotify application token (required for deploy notifications) |
| `MCP_WRITES` | — | Opt-in switch for mutating MCP tools (`1`, `true`, `yes` or `enabled`, case-insensitive). When unset/false, `POST /api/mcp` exposes read-only tools only. |
| `SESSION_TTL` | `2160h` | Sliding session lifetime as a Go duration (default 90 days). Applies to OIDC and legacy browser sessions. |
| `OIDC_ENABLED` | `true` if configured | Enable Authelia/OIDC SSO |
| `OIDC_ISSUER_URL` | — | OIDC issuer URL |
| `OIDC_CLIENT_ID` | — | OIDC client ID |
| `OIDC_CLIENT_SECRET` | — | OIDC client secret (or `OIDC_CLIENT_SECRET_FILE`) |
| `OIDC_REDIRECT_URL` | — | OIDC callback URL (`<server>/api/auth/oidc/callback`) |
| `SESSION_SECRET` | — | HMAC key for signed OIDC session cookies |

## Release → Docker Deploy

GitLens can act as a lightweight CD agent: when one of your projects publishes a new
release on GitHub, it pulls the latest container image and recreates the matching
container so it runs the new version.

The full guide — concept, both configuration methods, worked examples, backend
choice, and troubleshooting — lives in **[docs/deploy-targets.md](docs/deploy-targets.md)**.
The quick version:

1. **Subscribe to the `release` and `registry_package` events** on your GitHub
   webhook (the existing push webhook works — just add the events; the URL stays
   `/webhook/github`). `registry_package` is important because release workflows
   usually create the GitHub release before building and pushing the container
   image, so only the package event fires once the new image actually exists.
   GitLens also registers and repairs this webhook automatically: on startup (and
   every 6 hours) for every tracked repo of users with a GitHub token, when repos
   are added/imported in the UI, and when a GitHub token is saved. The public
   origin comes from `APP_URL` (or the origin of `GITHUB_REDIRECT_URL` /
   `OIDC_REDIRECT_URL`). The **Register Webhooks for All Repos** button in
   Settings remains available to trigger it immediately.
2. **Define deploy targets** one of two ways:
   - **Explicit config** via `DEPLOY_TARGETS` (JSON array) or `DEPLOY_TARGETS_FILE`:
     ```env
     DEPLOY_TARGETS=[{"repository":"martynvdijke/gitlens","image":"ghcr.io/martynvdijke/gitlens","container":"gitlens","tag_strategy":"release_tag"}]
     ```
   - **Container label auto-discovery** (alternative): add the label
     `gitlens.deploy.target=owner/repo` to any running container. GitLens inspects
     Docker on startup and infers image, container, and tag strategy from the runtime.
     Both methods can be combined; explicit targets win for the same repository.
3. **Mount the Docker socket** so GitLens can reach Docker (the official image
   includes the Docker CLI; the repo's `docker-compose.yml` mounts the socket
   already — needed for label discovery and container recreation):
   ```yaml
   volumes:
     - /var/run/docker.sock:/var/run/docker.sock
   ```
4. **(Optional) Configure Gotify** for deploy notifications (`GOTIFY_URL`, `GOTIFY_TOKEN`)

Tag strategy options:
- `release_tag` (default): uses the release tag, stripping the leading `v` prefix (e.g. `v1.2.3` → `1.2.3`)
- `latest`: always pulls `:latest`

> ⚠️ Use `DEPLOY_BACKEND=compose` for compose-managed containers — the default `api`
> backend recreates them without their compose env/network/volume configuration.

## Docker

### Local build

```bash
docker compose up --build
```

The Docker Compose setup reads `.env` automatically (via the `env_file` directive) and mounts volumes for persistent database and data storage. The app is available on port 6270.

Make sure you have created a `.env` file with your `GITHUB_CLIENT_ID` and `GITHUB_CLIENT_SECRET` before running.

### Using the published image

```bash
docker run -p 6270:6270 --env-file .env ghcr.io/martynvdijke/gitlens:latest
```

Pulling from `ghcr.io` requires authentication if the package is private. See [GitHub Packages docs](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry) for setup.

## Development

### Available tasks

| Task | Description |
|---|---|
| `task run` | Run the application |
| `task dev` | Run with hot-reload (Air) |
| `task test` | Run Go unit tests |
| `task test:e2e` | Run Playwright E2E tests |
| `task build` | Compile TypeScript and build Go binary |
| `task fmt` | Format Go code |
| `task generate` | Regenerate Ent ORM code from schema |
| `task tidy` | Tidy Go modules |
| `task docker:build` | Build Docker image |

### Running tests

```bash
# Unit tests
task test

# E2E tests (requires built binary)
task build
task test:e2e
```

## Project Structure

```
.
├── main.go                  # Application entry point
├── internal/
│   ├── forgejo/             # Forgejo/Gitea API client
│   ├── github/              # GitHub API client
│   ├── provider/            # Provider abstraction (GitHub + Forgejo interface)
│   ├── handlers/            # HTTP handlers (auth, dashboard, settings, webhook)
│   ├── middleware/           # Session management middleware
│   ├── sync/                # Data synchronization engine
│   ├── deploy/              # Docker deploy: config, discovery (container labels), pull + recreate / compose
│   ├── gotify/              # Gotify push notification client
│   └── ws/                  # WebSocket hub
├── ent/
│   ├── schema/              # Ent ORM schemas (User, Repository)
│   └── ...                  # Auto-generated Ent code
├── static/                  # Static files served to browser
│   ├── index.html           # Main HTML template (Go templates)
│   ├── style.css            # Stylesheet
│   └── favicon.ico          # Favicon
├── ts/                      # TypeScript source files
├── e2e/                     # Playwright E2E tests
├── trmnl/                   # TRMNL e-ink plugin (templates + settings)
├── Taskfile.yml             # Task runner tasks
├── Dockerfile               # Multi-stage Docker build
├── docker-compose.yml       # Docker Compose config
└── .releaserc.yaml          # Semantic release configuration
```

## Routes

| Route | Method | Description |
|---|---|---|
| `/` | GET | Home / dashboard |
| `/auth/github` | GET | GitHub OAuth login |
| `/auth/github/callback` | GET | GitHub OAuth callback |
| `/auth/forgejo` | GET | Forgejo OAuth login (optional `?instance=`) |
| `/auth/forgejo/callback` | GET | Forgejo OAuth callback |
| `/api/auth/oidc/login` | GET | OIDC SSO login (optional `?mobile=1` for Android one-time-code handoff) |
| `/api/auth/oidc/callback` | GET | OIDC SSO callback |
| `/api/auth/mobile/exchange` | POST | Exchange one-time mobile OIDC code for a signed session |
| `/auth/logout` | POST | Logout |
| `/dashboard` | GET | Dashboard partial |
| `/repos` | GET | Repository list (HTMX partial) |
| `/repos/{id}/sync` | POST | Sync single repo |
| `/repos/import-all` | POST | Import all GitHub repos |
| `/repos/{id}` | DELETE | Remove tracked repo |
| `/settings` | GET | Settings page |
| `/settings/interval` | POST | Update sync interval |
| `/settings/repos/available` | GET | List available repos |
| `/settings/repos/select` | POST | Import selected GitHub repos |
| `/settings/forgejo/disconnect` | POST | Disconnect Forgejo account |
| `/settings/forgejo/available` | GET | List available Forgejo repos |
| `/settings/forgejo/select` | POST | Import selected Forgejo repos |
| `/settings/forgejo/warning/dismiss` | POST | Dismiss cross-provider warning for a repo |
| `/repos/{id}/prs` | GET | List pull requests for a repo |
| `/repos/{id}/prs/{number}/merge` | POST | Merge a single pull request |
| `/repos/{id}/prs/{number}/close` | POST | Close a single pull request |
| `/repos/{id}/prs/merge-all` | POST | Merge all open pull requests |
| `/repos/{id}/prs/close-all` | POST | Close all open pull requests |
| `/prs/merge` | POST | Merge a single PR from the unified queue |
| `/prs/batch-merge` | POST | Merge selected PRs from the unified queue |
| `/prs/close` | POST | Close a single PR from the unified queue |
| `/prs/batch-close` | POST | Close selected PRs from the unified queue |
| `/webhook/github` | POST | GitHub webhook — push (sync), release/package (deploy), and workflow failure notifications |
| `/api/trmnl/summary` | GET | Public TRMNL summary — latest releases + CI failures (JSON) |
| `/api/mcp` | POST | Personal MCP server (Streamable HTTP, bearer token) — repos, open PR branches and CI failures |
| `/ws` | GET | WebSocket endpoint |
| `/ws/notifications` | GET | WebSocket endpoint for real-time browser notifications |
| `/api/v1/notifications/config` | GET | Public Firebase client config for push notifications (JSON) |
| `/api/v1/notifications/prefs` | GET | Get your notification preferences |
| `/api/v1/notifications/prefs` | POST | Update your notification preferences |
| `/api/v1/notifications/device` | POST | Register a device token for push notifications |
| `/api/v1/notifications/device` | DELETE | Unregister a device token |
| `/settings/notifications` | POST | Update notification preferences (HTMX) |
| `/admin/notifications` | POST | Update global notification and FCM settings (admin) |
| `/admin/notifications/test` | POST | Send a test notification (admin) |
| `/api/tokens` | POST | Create a personal API token (secret shown once) |
| `/api/tokens` | GET | List your API tokens (metadata only) |
| `/api/tokens/{id}` | DELETE | Revoke an API token |
| `/api/tokens/{id}/rotate` | POST | Rotate an API token (new secret, old revoked) |

## API Tokens

Machine clients can call token-protected API endpoints with a personal access
token instead of a browser session:

```
Authorization: Bearer glt_<your-token>
```

Create and manage tokens in **Settings → API Tokens** (or the `/api/tokens`
endpoints above). The secret is shown exactly once at creation — only its
SHA-256 hash is stored — and can be revoked or rotated at any time. Tokens
never expire by default; revocation is the control. Browser (HTMX) routes
keep using session authentication.

## MCP Server

GitLens exposes a personal [Model Context Protocol](https://modelcontextprotocol.io/)
server over Streamable HTTP at `POST /api/mcp`. It authenticates with the same
`Authorization: Bearer glt_<your-token>` personal access token and scopes every
tool to the repositories tracked by the token's owner. Cookies, browser
sessions and CSRF tokens are never accepted for MCP calls.

Set `MCP_WRITES=enabled` (or `1`, `true`, `yes`) to expose the mutating tools
listed below. When `MCP_WRITES` is unset or false, the server is read-only:
mutating tools are omitted from `tools/list` and rejected as unknown tools.
Write tools act with the token owner's stored provider credentials and always
verify repository ownership before changing anything.

Read tools (always available):

| Tool | Description |
|---|---|
| `get_overview` | Totals, DORA metrics, failing default branches, open/failing PR branches |
| `list_repositories` | Tracked repositories with status, language, provider and open-PR filters |
| `get_repository` | Full repository details plus its open and failing PR branches |
| `list_open_branches` | Open PR head branches with branch, base, CI build status and `failing` flag |
| `list_failing` | Failing default-branch repositories plus failing open PR branches |
| `list_events` | Recent workflow failure, release and PR-merge events |

Write tools (only when `MCP_WRITES` is truthy):

| Tool | Description |
|---|---|
| `merge_pull_request` | Merge one open PR in an owned repository |
| `close_pull_request` | Close one PR without merging |
| `rerun_pull_request_checks` | Re-queue failed workflow runs for a PR's head commit |
| `batch_merge_pull_requests` | Merge multiple PRs with per-item ownership checks |
| `batch_close_pull_requests` | Close multiple PRs with per-item ownership checks |
| `merge_passing_pull_requests` | Merge mergeable PRs with a passing stored CI status |
| `sync_repository` | Sync one tracked repository now |
| `import_all_repositories` | Import all GitHub repositories accessible to the stored token |
| `select_repositories` | Track selected repositories by provider repository ID |
| `remove_repository` | Stop tracking one repository |
| `renovate_all` | Dispatch `renovate.yml` to all tracked repositories |
| `rebase_renovate` | Trigger Renovate rebase-all via the Dependency Dashboard issue |
| `dispatch_workflow` | Dispatch a `workflow_dispatch` event to one or more repositories |
| `update_sync_interval` | Change sync interval (1-1440 minutes) |
| `update_umami` | Set or clear personal Umami analytics config |
| `set_eink_mode` | Enable or disable e-ink mode |
| `update_notification_prefs` | Update notification preference flags |
| `register_device` | Register or refresh an FCM device token |
| `unregister_device` | Remove one of your own device tokens |

Deliberately excluded from MCP: API token create/revoke/rotate, provider token
storage changes or clearing, account deletion, webhook auto-setup, and
admin/global/test configuration endpoints.

Example OpenCode remote MCP configuration:

```json
{
  "mcp": {
    "servers": {
      "gitlens": {
        "type": "remote",
        "url": "https://gitlens.example.com/api/mcp",
        "headers": {
          "Authorization": "Bearer {file:/root/.config/opencode/secrets/gitlens_token}"
        },
        "oauth": false,
        "disabled": false,
        "codemode": false
      }
    }
  }
}
```

Create a token in **Settings → API Tokens**, store it in the referenced secret
file, and keep that file readable only by its owner (`chmod 600`).

## TRMNL E-Ink Plugin

GitLens ships a [TRMNL](https://usetrmnl.com/) plugin that shows the latest
releases and CI failures from your tracked repositories on an e-ink display.

The plugin lives in the `trmnl/` directory in the trmnlp project layout:

```
trmnl/
├── .trmnlp.yml              # TRMNLP configuration (watches src/)
└── src/
    ├── settings.yml         # Plugin settings (polling, refresh, fields)
    ├── full.liquid          # Full-size layout: stats + releases + failures
    ├── half_horizontal.liquid
    ├── half_vertical.liquid
    └── quadrant.liquid
```

It polls the public endpoint `GET /api/trmnl/summary` once a minute. The
response is aggregate-only — repo names, release tags and workflow status —
and contains no user data, so it is safe to serve without authentication
(like the `/badge/:owner/:repo` shields).

To point the plugin at your own instance, set the `url` custom field in the
TRMNL plugin settings (e.g. `https://gitlens.example.com`); the default is
`https://gitlens.vandijke.xyz`. Releases and failing repos are each capped at
8 entries so the payload stays small for the device.

The plugin is linted on every pull request (the `trml` job in CI) and pushed
to your TRMNL account during the release pipeline. To enable the push, add a
`TRML_TOKEN` Actions secret in the repository settings (your TRMNL account API
key) before the first release; without it the push step fails but CI lint and
the rest of the release still run.

## License

MIT
