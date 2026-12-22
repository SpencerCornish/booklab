# CI and deploy standard

This standard is generic: `<svc>` is the service name, and `<owner>` is the GitHub owner the images are published
under. Every repo that follows it keeps an identical copy. Anything specific to one repo goes in that repo's own plan
or ops docs. Anything specific to a particular server (paths, schedule, ports, the proxy, where notifications go, other
services on the same machine) stays on that server and never goes into a repo. Each repo has to work on its own, on
anyone's server.

## Goals

1. Dependency PRs that pass CI can merge without a person reading them.
2. Every green commit on `master` deploys itself, with no hands on the server, and a bad build rolls itself back.
3. Every service that follows this standard deploys the same way, so knowing one means knowing the others.

## The flow at a glance

```
PR ──► CI jobs ──► ci-ok (the only required check) ──► merge (Renovate automerges patch/minor)
                                                            │
master push ──► same CI jobs, plus build image once ──► push :<sha> ──► ci-ok green ──► promote :<sha> → :stable
                                                                                             │
server schedule (after the backup) ──► scripts/deploy.sh ──► pull :stable ──► start app (migrates on startup)
                                                                ──► health reports new sha?  yes → done
                                                                                             no  → previous image back
                                    ──► host wrapper reads the run report ──► notify + heartbeat
```

Nothing in GitHub can reach the server. The server pulls a public image on its own schedule.

## 1. CI

### Required jobs

All of these feed `ci-ok`. Each repo may add more (for example E2E suites); it may not drop any.

| Check | Command or tool | Why |
|---|---|---|
| Formatting | `test -z "$(gofmt -l .)"` | |
| Lint | `golangci-lint run` (pinned version; the default linters include `govet` and `staticcheck`) | Deprecations and misuse after upgrades |
| Module hygiene | `go mod tidy && git diff --exit-code`, `go mod verify` | `go.mod`/`go.sum` drift from dependency PRs |
| Vulnerabilities | `govulncheck ./...` | Also runs nightly, see below |
| Generated code | `sqlc diff` (pinned version) | Hand edits to generated query code |
| Go tests | `go test -race -count=1 ./...` against a real Postgres of the **same major as production** | Background workers make races likely |
| Frontend | `pnpm install --frozen-lockfile`, `tsc`, `vitest`, `vite build` | |
| Migrations | Idempotency check and upgrade test, see §4 | |
| Image | Build the production image once, start it with Postgres, run the repo's smoke suite against it | The Dockerfile, embedded frontend, startup and migrations are only tested here |
| Renovate config | `renovate-config-validator` | A broken config fails silently |

### `ci-ok`

One job that `needs:` every other job. It is the **only** required status check in branch protection, so jobs can be
added or renamed without touching repo settings. It must handle skipped and cancelled jobs, not just failed ones:

```yaml
ci-ok:
  if: always()
  needs: [go, web, migrations, image]   # every other job
  runs-on: ubuntu-latest
  steps:
    - run: |
        echo '${{ toJSON(needs) }}' | jq -e 'all(.[]; .result == "success")'
```

### Versions come from one place

| Tool | Source of truth | Read by |
|---|---|---|
| Go | `go.mod` (`go` directive) | `setup-go` (`go-version-file: go.mod`), Dockerfile `ARG` updated by Renovate |
| Node | `.tool-versions` | `setup-node` (`node-version-file: .tool-versions`), Dockerfile `ARG` updated by Renovate |
| pnpm | `packageManager` in `web/package.json` | `pnpm/action-setup` (reads it), Dockerfile `npm install -g pnpm@<ver>` updated by Renovate. **No corepack**: Node stops bundling it from v25. |
| Postgres | Major pinned in prod compose | CI service container uses the same major |
| GitHub Actions | Commit SHA with a `# vX.Y.Z` comment | Renovate bumps them |
| Base images | Tag plus `@sha256:` digest | Renovate bumps them |

### Scheduled run

A nightly workflow on `master` runs the full suite, including anything that is skipped on PRs or needs secrets, plus
`govulncheck`. It finds new CVEs and flaky tests without anyone opening a PR. A failure notifies through GitHub but does
not block deploys; `:stable` is gated per commit (see §2).

## 2. Image

### Build contract

- **Built once per `master` commit in CI.** The server never builds.
- **Multi-stage build**: frontend, then Go, then a minimal `alpine` runtime pinned by digest. The runtime image runs
  as a **non-root** user.
- **Go flags**: `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}"`, where `VERSION` is the
  full git SHA (`dev` for local builds).
- **OCI labels**: `org.opencontainers.image.revision=${VERSION}`, `org.opencontainers.image.source=<repo url>`.
- **Nothing environment-specific is baked in.** No `VITE_*` keys, URLs or secrets at build time; the frontend reads what
  it needs from the API at runtime. The image CI tests and the image production runs are the same image.
- **Platforms** come from the repo variable `IMAGE_PLATFORMS`, defaulting to `linux/amd64`.

### Tags

The image name is `ghcr.io/<owner>/<svc>`. CI derives it from `github.repository`, lowercased because GHCR requires
lowercase names, so a fork publishes to its own namespace without any edits.

| Tag | Moves? | Set by |
|---|---|---|
| `ghcr.io/<owner>/<svc>:<full sha>` | Never | The image job on a `master` push |
| `ghcr.io/<owner>/<svc>:stable` | Yes | The promote job, only after `ci-ok` passes on that same `master` run |

Promote re-tags the already-tested image (`docker buildx imagetools create --tag …:stable …:<sha>`); it never
rebuilds. PR runs build and test the image but do not push it. GHCR packages are **public**, so the server needs no
registry credentials.

Branch protection does not need to require branches to be up to date: the `master` run is what gates `:stable`, so a
merge that only breaks once combined with another never gets deployed.

## 3. Runtime contract

These are the things `deploy.sh` and the compose file rely on. Every app that follows this standard provides them.

### Migrations on startup

The app applies its embedded migrations on startup, before it starts listening. Before
running them, it compares the database's version with the newest migration in the binary:

| Database is… | App does |
|---|---|
| Behind the binary | Applies the pending migrations, then starts. Exits non-zero if one fails. |
| Equal | Starts |
| Dirty at a version the binary knows | Exits non-zero: "migration N failed; see the recovery steps" (today's behaviour) |
| **Ahead of the binary**, dirty or not | Logs a warning and **starts** without migrating |

The last row is what makes rolling back to the previous image work. Without it, golang-migrate errors on a version it
doesn't know, and the old image restart-loops. "Ahead and dirty" is safe to start on too: the failed migration
belongs to a newer release, ran in a transaction (§4 rule 4) and was rolled back, so the schema is still one this binary
understands.

### Health

`GET /api/health` → `200 {"status":"ok","version":"<full sha>"}`

- No database call. By the time the server is listening, migrations have already run.
- `version` is the `-X main.version` value, the same as the image's `revision` label.

### Shutdown

On `SIGTERM`: stop accepting connections, drain in-flight HTTP requests (about 10s), cancel background workers and wait
for the current unit of work to finish. In Go, `ListenAndServe` returns as soon as `Shutdown` starts, so `main` has to
wait for `Shutdown` and the workers to return before it exits. Background work must be safe to stop mid-run and pick up
again on the next start (claim rows, use idempotency keys).

### Production compose shape

```yaml
services:
  db:
    image: postgres:<major>-alpine@sha256:…
    environment:
      POSTGRES_DB: <svc>         # deploy.sh reads POSTGRES_USER / POSTGRES_DB inside this container
      POSTGRES_USER: <svc>
    # unchanged: restart, healthcheck, bind-mounted data

  app:
    image: ${APP_IMAGE:-ghcr.io/<owner>/<svc>}:${APP_TAG:?run scripts/deploy.sh}
    restart: unless-stopped
    env_file: .env
    environment:
      DATABASE_URL: postgres://…@db:5432/<svc>?sslmode=disable
    ports:
      - "${APP_BIND:-127.0.0.1}:${APP_PUBLISH_PORT:-8080}:8080"   # loopback by default; TLS proxy in front
    stop_grace_period: 30s
    healthcheck:
      test: ["CMD-SHELL", "wget -qO- http://127.0.0.1:8080/api/health >/dev/null || exit 1"]
      interval: 10s
      timeout: 3s
      retries: 3
    depends_on:
      db: { condition: service_healthy }
```

- The services are always named `app` and `db`.
- `APP_TAG` has no default, so a bare `docker compose up` can't pull a newer `:stable` behind `deploy.sh`'s back and
  leave its rollback state wrong. For manual commands use `APP_TAG=$(cat deploy/state/current) docker compose …`.
- There is no `build:` key in the production file.
- **Server-specific changes go in `docker-compose.local.yml`**, which is gitignored and never committed. Examples:
  joining a reverse proxy's Docker network instead of publishing a port, extra labels, or resource limits.
  `deploy.sh` includes the file when it exists. On the server, set `COMPOSE_FILE` in `.env`
  (`docker-compose.prod.yml`, plus `:docker-compose.local.yml` if you have one) so manual `docker compose` commands
  see the same configuration. `deploy.sh` uses `COMPOSE_FILE` when it's set.

## 4. Database migrations

### Rules

These apply to every migration after the repo's **baseline** (the last file that predates this standard). Files at or
before the baseline are never edited.

1. **Backward-compatible with the previous release (expand, then contract).** After a migration runs, the previous
   image must still work against the new schema, because that is what rollback runs.
   - Fine in the same release as the code that uses it: new tables, new columns that are nullable or have a default,
     new indexes, new constraints that existing rows and the previous code both satisfy.
   - Must wait for a later release (after the code that stopped using it is live): dropping or renaming columns or
     tables, narrowing types, `SET NOT NULL` on existing columns, tightening constraints.
   - Renames take three releases: add the new column and backfill it; code writes both and reads the new one; drop
     the old column.
2. **Idempotent.** Running a file again against a database where it has already been applied succeeds and changes
   nothing. That makes recovering from a half-finished run or a `force` safe.

   | Instead of | Write |
   |---|---|
   | `CREATE TABLE t` | `CREATE TABLE IF NOT EXISTS t` |
   | `ADD COLUMN c` | `ADD COLUMN IF NOT EXISTS c` |
   | `CREATE INDEX i` | `CREATE INDEX IF NOT EXISTS i` |
   | `DROP …` | `DROP … IF EXISTS` |
   | `ADD CONSTRAINT k` | `ALTER TABLE t DROP CONSTRAINT IF EXISTS k, ADD CONSTRAINT k …` (one statement) |
   | `CREATE TYPE e` | `DO $$ BEGIN CREATE TYPE e …; EXCEPTION WHEN duplicate_object THEN NULL; END $$;` |
   | `ALTER TYPE e ADD VALUE 'v'` | `ALTER TYPE e ADD VALUE IF NOT EXISTS 'v'` |
   | `UPDATE t SET c = …` (backfill) | `UPDATE t SET c = … WHERE c IS NULL` (or another guard that makes a second run a no-op) |
   | `INSERT` seed rows | `INSERT … ON CONFLICT DO NOTHING` |
3. **A migration ships in its own PR.** A PR that adds a migration contains only:
   - the migration file;
   - code generated from the schema (for example sqlc output);
   - tests or docs about the migration itself.

   The business logic that uses the new schema follows in a later PR. Because the migration PR's CI runs the
   *existing* code and tests against the *new* schema, it checks rule 1 automatically. It also means the migration
   and the code can each be reverted alone. Where practical, merge the code PR after the migration has been deployed.

   This rule is kept through agent notes (`CLAUDE.md`) and review, not a CI check.
4. **Transactional.** Each file is wrapped in `BEGIN; … COMMIT;`. The one exception is `CREATE INDEX CONCURRENTLY`,
   which goes alone in its own file.
5. **Forward-only in production.** Down migrations never run in production. New migrations don't need a `.down.sql`.
   To undo a change, write a new forward migration or restore the pre-deploy backup.

### Recovering a failed migration

A failed migration rolls back its own transaction, but golang-migrate marks the version dirty. The new image exits
during startup, `deploy.sh` sees it fail the health check, and it restarts the previous image. That image starts
because the database is "ahead and dirty" (§3). `deploy.sh` exits 2 with the migration error in its run report. To
recover:

1. Fix the migration in a new PR.
2. Clear the dirty flag:

   ```sh
   docker compose exec -T db sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c \
     "UPDATE schema_migrations SET version = <N-1>, dirty = false"'
   ```

3. Deploy again. The fixed file is safe to rerun (rule 2).

### CI enforcement

- **Idempotency check.** On a fresh database: apply all migrations, then dump the schema (`pg_dump --schema-only`). Then
  re-execute every post-baseline `.up.sql` directly (`psql -v ON_ERROR_STOP=1 -f`), dump again, and diff. It must
  succeed with an empty diff.
- **Upgrade and rollback test**, against the image built in that run:
  1. Start the current `:stable` image (it migrates on startup). Load representative data through the API.
  2. Swap in the **new** image, which applies its migrations on startup. Run the smoke suite. The data from step 1
     must still be there.
  3. Swap the **previous** image back in against the new schema. Its health and a read-only smoke pass must succeed.
     This checks rule 1 against the image that is actually deployed. That matters because nightly deploys can bundle
     several merges, so "the previous release" can be older than the commit before the migration PR.
- **Recommended: [squawk](https://squawkhq.com)** on post-baseline migrations. It flags operations that lock or break
  compatibility, which backs up rule 1.

## 5. Deploy

### `scripts/deploy.sh` (in each repo, reviewed like code)

Run from the deployment directory on the server. Usage: `scripts/deploy.sh [--no-backup-check]` (`--resume` is
used internally by step 4).

Compose files come from `COMPOSE_FILE` if it's set. Otherwise the script uses `docker-compose.prod.yml`, plus
`docker-compose.local.yml` if it exists. The script never sends notifications itself; see the run report below.

1. **Pull** `${APP_IMAGE}:stable` and read its `revision` label → `NEW`.
2. **Compare** with `deploy/state/current` → `CUR`. If they match, record "up to date" and exit 0.
3. **Check the backup.** Unless `--no-backup-check` is given, require a file matching `$BACKUP_GLOB` modified within
   the last 2 hours. Otherwise exit 1 with "run the backup first". The scheduled run puts the backup in front, so this
   only catches manual runs.
4. **Sync the checkout** so the compose file and scripts match the image: `git fetch`, `git checkout --detach $NEW`,
   then `exec` the new `scripts/deploy.sh --resume $NEW`. That way a change to the script or compose file ships with
   the image it belongs to. The working tree must be clean (otherwise exit 1). Server-specific changes therefore live
   only in gitignored files (`.env`, `docker-compose.local.yml`), never as edits or stashes on tracked files.
   On rollback (step 9), check out `$CUR` again before restarting the previous image.
5. **Record the schema version** (`version` and `dirty` from `schema_migrations`, read with `psql` inside the `db`
   container) → `SCHEMA_FROM`.
6. **Start** the new image: `APP_TAG=$NEW docker compose up -d app`. It applies any pending migrations on startup.
7. **Gate on health.** Poll `docker compose exec -T app wget -qO- http://127.0.0.1:8080/api/health` until
   `version == $NEW`, with a 90s timeout. This goes through the container, so it works however the port is published.
   A failed migration shows up as a container that never becomes healthy.
8. **On success**: record the schema version again → `SCHEMA_TO`. Write `NEW` to `deploy/state/current` and `CUR` to
   `deploy/state/previous`. If `$PUBLIC_URL` is set, also check `$PUBLIC_URL/api/health`. A failure there means the
   proxy or DNS is broken, not the app, so it exits 4 without rolling back.
9. **On failure**: save the new container's last 50 log lines, then `APP_TAG=$CUR docker compose up -d app` and wait
   for health. If health comes back, exit 2 (rolled back). If not, exit 3 (down; needs a person).

Exit codes: `0` deployed or already up to date · `1` precondition failed · `2` new image unhealthy, rolled back ·
`3` rollback failed · `4` deployed, but the public URL check failed.

All output is timestamped lines on stdout. The script is POSIX `sh` plus `docker` and `curl`, and is checked by
`shellcheck` in CI.

**First deploy and manual deploys:** run the script by hand. `deploy/state/` is created on the first run and is
gitignored. On the first run there is no `CUR`, so there is nothing to roll back to: if the new image fails, the script
exits 3 and leaves it to the person running it.

### Run report

Every run, including "up to date" and failed preconditions, writes two files for whatever runs the script to read:

- `deploy/state/last-run.env`: one `KEY="value"` per line, safe to `source` from `sh`:

  | Key | Example |
  |---|---|
  | `SERVICE` | `booklab` |
  | `RESULT` | `deployed`, `up-to-date`, `rolled-back`, `down`, `precondition-failed`, `public-check-failed` |
  | `EXIT_CODE` | `0` |
  | `FROM_REV`, `TO_REV` | full SHAs (`TO_REV` is the image that was attempted) |
  | `SCHEMA_FROM`, `SCHEMA_TO` | `19`, `20` (with a `dirty` suffix if dirty) |
  | `SOURCE_URL` | the image's `source` label, for building a compare link |
  | `HEALTHY_AFTER_S` | `7` |
  | `STARTED_AT`, `FINISHED_AT` | RFC 3339 timestamps |
  | `MESSAGE` | one line, such as `migration 20 failed: column "x" already exists` |

- `deploy/state/last-run.log`: the full output, plus the failed container's log lines.

### Running it on a schedule (host side)

The schedule, paths, backup command and notification targets belong to the server, not the repo. Whatever runs the
deploy (a cron entry, a systemd timer) should:

1. Run the backup, and check it (a non-empty file, `pg_restore --list` succeeds).
2. Run `scripts/deploy.sh` **only if the backup succeeded**. Chain them; don't just schedule them close together.
3. Read `last-run.env` and send a report: a short one on success, a loud one on failure.
4. Send a heartbeat to a monitor **on a different machine** after every run. A run that never happens (a broken cron,
   a dead host, a hung script) can't report itself, so something outside has to notice the silence.

Pick a time that is quiet for the app's background jobs. A merge goes live on the next scheduled run; to deploy
sooner, run `scripts/deploy.sh` by hand.

## 6. Dependency updates (Renovate)

Each repo has its own `renovate.json`. The policy below is shared and should stay identical across repos:

- `extends`: `config:recommended`, `helpers:pinGitHubActionDigests`, `docker:pinDigests`.
- `minimumReleaseAge: "3 days"`, as a supply-chain buffer.
- **Automerge** `patch`, `minor`, `pin` and `digest` updates once `ci-ok` passes (`platformAutomerge`). Majors open a
  normal PR.
- **Never automerge Postgres majors.** They need a data-directory upgrade; put them behind
  `dependencyDashboardApproval`.
- **Group** so duplicated pins move together: the Go toolchain (`go.mod`, `.tool-versions`, Dockerfile); Node and pnpm;
  sqlc (Makefile and CI); and each family of tightly coupled packages (React with `@types/react`, Tiptap, Stripe).
- Custom regex managers for any version not natively understood, such as a tool installed by `curl` in a workflow.
- `postUpdateOptions: ["gomodTidy"]`.
- `lockFileMaintenance` weekly, automerged.

Renovate PRs come from branches in the repo, so they get the repo's Actions secrets. Secret-gated tests therefore
**must fail, not skip, when `CI=true` and the secret is missing**.

## 7. Repo settings checklist

- [ ] Branch protection on `master`: pull request required, `ci-ok` required, "up to date" **not** required.
- [ ] "Allow auto-merge" and "Automatically delete head branches" turned on.
- [ ] Renovate GitHub app installed for the repo.
- [ ] GHCR package set to public and linked to the repo.
- [ ] Secrets needed by gated tests added as repo Actions secrets.

## 8. When to turn things on

| Turn on… | Only after… |
|---|---|
| Renovate automerge | `ci-ok` exists and is required, all §1 checks are in place, and secret-gated tests fail rather than skip |
| Promote to `:stable` | The image job tests the built image, and the upgrade test passes |
| Scheduled deploys | The runtime contract (§3) and `deploy.sh` are shipped, and one manual `deploy.sh` run has succeeded on the server |
