# Running CI

For instance admins: how to turn CI on, add build machines, keep it healthy, and get it back after a restore. Every setting is in [api/config.md](../api/config.md); this page is the order to do things in.

## The parts

```
 git2 instance (Compose or Kubernetes)               build host (a separate VM)
 ┌───────────────────────────────────────┐           ┌───────────────────────────┐
 │ git-svc ──push──► ci-svc :9090        │           │ git2-runner               │
 │                   ci-svc :9091 ◄──────┼── TLS ────┤   asks for jobs, streams  │
 │                     │                 │           │   logs, reports results   │
 │           PostgreSQL (ci_svc), Redis  │           │ Docker Engine: one        │
 └───────────────────────────────────────┘           │ container per job         │
                                                     └───────────────────────────┘
```

- **ci-svc** runs next to the other git2 services. It turns pushes into pipelines, keeps the job queue, logs and CI secrets in PostgreSQL, and hands jobs to runners. It keeps nothing on disk, so you can replace it or run several.
  - Port **9090** is internal: Dash, the console and git-svc call it. Never publish it.
  - Port **9091** is for runners, and the only one build hosts need.
- **git2-runner** runs on build hosts. It dials out to 9091, so the build host needs no open port. It holds only its own token: no database password, no secrets key. It runs other people's code with Docker, so keep it **off the machine that runs git2**.

## 1. Turn CI on

With `git2ctl` (git2-deploy):

```sh
sudo ./git2ctl install --url https://git.example.com --tls-dir /etc/git2/tls --with-ci
```

`--with-ci` runs ci-svc, writes a new `GIT2_CI_SECRETS_KEY` into `git2.yaml`, has git-svc deliver every push to ci-svc, and waits until ci-svc is healthy. On an existing instance, set `with_ci: true` in `git2.yaml` and run `sudo ./git2ctl upgrade`.

> **Turning CI on later replays old pushes.** Until a subscriber is configured, git-svc keeps every push event in `git_svc.outbox` (git2-codeplane ADR 0014). When CI is turned on, they are all delivered, and **every past push whose commit has a `.git2-ci.yml` starts a pipeline at once**. To avoid that, see how many are waiting before you turn CI on:
> ```sh
> docker compose exec postgres psql -U git2 -d git2 -c "SELECT count(*) FROM git_svc.outbox WHERE published_at IS NULL AND event_type = 'git.v1.RepositoryPushed'"
> ```
> If there are many, turn CI on at a quiet time and cancel the old pipelines afterwards, or ask the Git core owner how to mark them delivered.

With Compose directly, in `compose/.env`:

```sh
GIT2_CI_SECRETS_KEY=<openssl rand -base64 32>
GIT2_GITSVC_EVENT_SINKS=ci-svc:9090=git.v1.RepositoryPushed
```

```sh
docker compose --profile git-svc --profile ci up -d
docker compose ps ci-svc        # healthy after a few seconds
```

ci-svc refuses to start, and says why in `docker compose logs ci-svc`, when:
- git2's migrations 003, 006 or 007 are not applied (the `migrate` service applies them first);
- `GIT2_CI_SECRETS_KEY` is missing, or is not the key the stored secrets were encrypted with. The message names both keys.

**Artifacts** need a bucket. Set `GIT2_CISVC_BUCKET_URL`: the instance bucket that backups use, either `file:///var/lib/git2/bucket` (a directory, on one machine) or `s3://<bucket>?region=<region>&endpoint=<url>&use_path_style=true` with `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`. ci-svc writes only under `ci/`. Without it, jobs keep no artifacts and say so in their log. `GIT2_CISVC_ARTIFACT_MAX_MB` (default 10, the largest download Dash serves) caps one job's.

**Keep `GIT2_CI_SECRETS_KEY` with your backups.** Every CI secret is encrypted with it; without it they are unreadable. `git2ctl` keeps it in `git2.yaml`, which the backup includes.

## 2. Add a build host

On a VM with Docker Engine:

1. **Get a registration token** on the git2 instance. It is valid for one hour and works once:
   ```sh
   docker compose exec ci-svc /usr/local/bin/ci-svc registration-token -description build-01
   # g2rt_…   (only the token goes to stdout; its expiry goes to stderr)
   ```
   The console will offer this as a button (git2#36). `-expires-in 24h` gives a longer validity, up to `168h`.
2. **Install and register the runner** on the build host. Either as a binary with systemd ([runners.md → As a systemd service](../api/runners.md#as-a-systemd-service)), or as a container:
   ```sh
   docker volume create git2-runner
   docker run --rm -v git2-runner:/etc/git2-runner ghcr.io/git2-project/git2-runner:<tag> \
     register -url https://git.example.com:9091 -token <token> -labels linux,docker
   docker run -d --name git2-runner --restart unless-stopped \
     -v git2-runner:/etc/git2-runner -v /var/run/docker.sock:/var/run/docker.sock \
     --group-add "$(stat -c %g /var/run/docker.sock)" ghcr.io/git2-project/git2-runner:<tag> run
   ```
3. **Labels** decide which jobs it takes: a job with `tags: [deploy]` runs only on runners labelled `deploy`. Jobs without tags run anywhere. Give machines with special access (deploy keys, a GPU, arm64) a label, and tell your users.
4. **Check it:** the runner's log says it is waiting for jobs; push a commit with a `.git2-ci.yml` and watch the job run.

**Reaching port 9091.** By default Compose publishes 9091 on `127.0.0.1` only, which suits a runner on the instance itself (a test setup). For runners on other hosts, ci-svc needs TLS on 9091 (`GIT2_CISVC_RUNNER_TLS_CERT` and `_KEY`) and a public bind address. That is being added to Compose (git2-deploy#35). Until then, use a private network between the instance and the build hosts, never plain gRPC over the internet: runners send their token on that port.

Each runner runs **one job at a time**. For more parallel jobs, register more runners (on more hosts, or several on one big host, each with its own config). Never run two runners with the same config.

Per-job limits are in the runner's `config.json`, section `docker`: `memory_mb` (default 2048), `cpus` (2), `pids_limit` (1024).

## 3. Look after it

**Runners** are online (asked for work in the last 90 s), offline, or paused. A paused runner finishes its job and takes no new ones. Pause it before maintenance on its host. The console shows runners, their Docker host and the running job containers (git2#36, git2#54); its API is [`RunnerAdminService`](../api/runners.md#runneradminservice-for-the-console).

**Deleting a runner** revokes its token at once; the runner then stops with "unauthenticated". To move a build host, register it again.

**Instance secrets** (every repository's jobs get them) are set in the console (git2#36). Repository owners set repository secrets in Dash.

**Is ci-svc well?** `docker compose exec ci-svc /usr/local/bin/ci-svc health` says whether it serves. Whether PostgreSQL, Redis and the bucket answer is on its metrics port, inside the instance network: `GET http://ci-svc:9092/healthz` (the console's health dashboard reads it), or `ci-svc health -service redis` for one. ci-svc keeps serving while one is down and recovers when it is back. With Prometheus, scrape `ci-svc:9092/metrics` for the queue, waits, job durations and failures; the list and starter queries are in [observability.md](../api/observability.md).

**Build hosts fill up** with pulled images. Each job's container, network and volume are removed when it ends, but images stay for the next job. Prune old ones now and then: `docker image prune -a --filter until=168h`.

### Look at a pipeline

Until Dash's pipeline pages are there (git2#35), read the database, read-only:

```sh
docker compose exec postgres psql -U git2 -d git2 -c "
  SELECT p.created_at, p.ref, left(p.commit_sha, 8) AS sha, p.status, j.name, j.status AS job, j.failure_reason, j.exit_code
  FROM ci_svc.pipelines p JOIN ci_svc.jobs j ON j.pipeline_id = p.id
  ORDER BY p.created_at DESC, j.stage_index, j.name LIMIT 20"

# a job's log
docker compose exec postgres psql -U git2 -d git2 -At -c "
  SELECT convert_from(string_agg(data, ''::bytea ORDER BY \"offset\"), 'UTF8')
  FROM ci_svc.job_log_chunks WHERE job_id = '<job id>'"
```

Never change these tables by hand; ci-svc owns them.

## 4. Upgrade

- **ci-svc:** a new image, then `docker compose up -d ci-svc` (or `git2ctl upgrade`). It drains for up to 20 s; runners retry and carry on. If the new version needs a new migration, `migrate` applies it first; ci-svc refuses to start until it is there.
- **Runners:** upgrade any time, one at a time. SIGTERM lets the current job finish first (`docker stop -t 3600 git2-runner`, or `systemctl stop`). Old and new runners work with the same ci-svc.
- Image tags: `:X.Y.Z` for releases, `:main` follows every merge ([config.md → Images](../api/config.md#images)). Pin a release in production.

## 5. Backup and restore

CI's state is the `ci_svc` schema in PostgreSQL and the key, both in git2's nightly snapshot, plus the artifacts under `ci/` in the instance bucket, which a restore keeps using. Build hosts hold nothing worth keeping.

After a restore:
- Jobs that were running at backup time fail as **runner lost** within about a minute, and their pipelines finish. Retry them. Pending jobs simply run. A job that was pending at backup time runs **again**, even if it already ran after the backup on the old server: check jobs that deploy.
- Runners registered before the backup reconnect by themselves. Runners registered after it are unknown to the restored database: they stop with "unauthenticated", and you register them again.
- Pushes made after the backup are not in the restored repositories either, so their pipelines are gone too. Push again.
- An artifact whose bytes are missing from the bucket shows as not found; nothing else breaks.

## Troubleshooting

| Symptom | Check |
|---|---|
| ci-svc keeps restarting | `docker compose logs ci-svc`: a missing table means migrations; a key mismatch means `GIT2_CI_SECRETS_KEY` is not the one the secrets were made with (a database restored without its key) |
| A push starts no pipeline | Is `GIT2_GITSVC_EVENT_SINKS=ci-svc:9090=git.v1.RepositoryPushed` set on git-svc? Without it, `docker compose logs git-svc` says `event relay off` at startup, and `SELECT count(*) FROM git_svc.outbox WHERE published_at IS NULL` shows pushes waiting for delivery. Is `.git2-ci.yml` in the pushed commit? `SELECT event_type, processed_at, last_error FROM ci_svc.inbox ORDER BY received_at DESC LIMIT 5` shows whether ci-svc got the push and what failed |
| A pipeline is `FAILED` with no jobs | the file is invalid; its `error_message` lists the lines |
| Jobs stay pending | no online, unpaused runner has all of the job's tags. Compare the job's `tags` with the runners' labels |
| A runner logs "unauthenticated" and stops | it was deleted, or registered after the backup you restored. Register it again |
| Jobs fail as runner system failure before their script | the log says why: git-svc was busy for over 90 s (many large repositories at once; it retries first), or the commit is larger than `GIT2_CISVC_SOURCE_MAX_MB` (default 256) |
| Jobs fail as image pull failure | the build host can't reach the registry, or the image is private (not supported) |
| Jobs log "ci-svc keeps no artifacts" | `GIT2_CISVC_BUCKET_URL` is not set |
| ci-svc stops at startup with "open bucket" | the bucket URL's path, name or options are wrong, or the S3 credentials are missing |
| A runner can't connect | port 9091 reachable from the build host? `https://` with TLS on 9091, `http://` without; a TLS certificate the build host trusts |
