# Using CI

git2 runs your tests on every push. You describe the work in a file, `.git2-ci.yml`, at the root of your repository. This page shows how to write it, and what to do when something fails.

## How it works

1. You push a branch or a tag.
2. git2 reads `.git2-ci.yml` **at the commit you pushed** and creates a **pipeline**: one run of the file for that commit. A commit without the file starts nothing.
3. The pipeline's **jobs** are grouped into **stages**. The jobs of one stage run at the same time; the next stage starts when all of them succeeded.
4. Each job runs on a **runner**, a build machine your instance admin set up. It starts a fresh container from the job's image, puts your commit's files in `/workspace`, and runs the job's `script` there.
5. You watch the log live, and see each job end as passed or failed with a reason.

Pushing several branches at once starts one pipeline per branch and tag. Deleting a branch starts nothing. **Merging a merge request in Dash counts as a push** to the target branch, so it starts that branch's pipeline too.

## Your first pipeline

Add `.git2-ci.yml` to the root of your repository:

```yaml
check:
  image: alpine:3.20
  script:
    - test -f README.md
    - echo "commit $CI_COMMIT_SHA on $CI_COMMIT_REF_NAME"
```

Commit it and push. The pipeline appears on your repository's **Pipelines** page in Dash, with one job, `check`, in the default stage `test`. Open the job to follow its log.

> Dash's pipeline pages are being built (git2#35). Until they are there, your instance admin can show you a pipeline (see [Running CI → Look at a pipeline](running-ci.md#look-at-a-pipeline)).

## Stages and jobs

```yaml
stages: [build, test]

build:
  stage: build
  image: golang:1.26
  script:
    - go build ./...

test:
  stage: test
  image: golang:1.26
  script:
    - go test ./...

lint:
  stage: test
  image: golangci/golangci-lint:v2.5
  script: golangci-lint run
```

- `build` runs first. `test` and `lint` run together once `build` passed.
- If a job fails, the jobs of later stages are **skipped**, and the pipeline fails.
- Without `stages`, the stages are `build`, `test`, `deploy`. A job without `stage` is in `test`.
- `script` is one command or a list. Each command is printed, then run by `/bin/sh`; the job fails at the first command that exits with a non-zero code.

Repeating the same keys in every job is tiresome. Put them in a **template**, a key that starts with a dot, and merge it in with YAML anchors:

```yaml
.go: &go
  image: golang:1.26
  variables:
    CGO_ENABLED: "0"

build:
  <<: *go
  stage: build
  script: go build ./...
```

More complete files for Go, Node.js and Python are in [examples/](examples/).

## Images

`image` is any **public** image with `/bin/sh`: `alpine`, `golang`, `node`, `python`, and so on. Pin a version (`node:22-alpine`, not `node`), so a new release of the image can't break your pipeline overnight.

- Images from a private registry are not supported yet.
- A job can't build Docker images: it never sees the build host's Docker. Containers that start other containers are left out on purpose, since runners run other people's code.
- If the image can't be pulled (a typo, a missing tag), the job fails as **image pull failure**.

## Variables

```yaml
variables:            # for every job
  APP_ENV: test

test:
  image: alpine:3.20
  variables:          # for this job; wins over the file's
    APP_ENV: ci
  script: echo "$APP_ENV on $CI_COMMIT_BRANCH"
```

git2 sets these in every job:

| Variable | Example |
|---|---|
| `CI`, `GIT2_CI` | `true` |
| `CI_COMMIT_SHA` | `9fceb02d0ae598e95dc970b74767f19372d61af8` |
| `CI_COMMIT_REF` | `refs/heads/main` |
| `CI_COMMIT_REF_NAME` | `main` |
| `CI_COMMIT_BRANCH` or `CI_COMMIT_TAG` | `main`; only the one that applies |
| `CI_PIPELINE_ID`, `CI_JOB_ID` | IDs |
| `CI_JOB_NAME`, `CI_JOB_STAGE` | `test`, `test` |
| `CI_REPOSITORY_ID` | the repository's ID |

Names starting with `CI_` or `GIT2_` are reserved for git2.

## Secrets

Passwords and tokens never go in `.git2-ci.yml`: anyone who can read the repository can read the file. Store them as **CI secrets** instead:

- **Repository secrets**, set by someone who may change the repository's settings, in the repository's settings in Dash (git2#35).
- **Instance secrets**, set by an instance admin in the console (git2#36), reach every repository's jobs. A repository secret with the same name wins.

Every job gets them as environment variables:

```yaml
deploy:
  stage: deploy
  image: alpine:3.20
  script:
    - ./scripts/deploy.sh      # reads $DEPLOY_TOKEN
```

- Nobody can read a secret back, not even an admin. To change one, set it again.
- In the log, a secret's value is replaced by `[MASKED]`. That catches accidents only. A script that wants to leak a secret can, so give secrets only to repositories whose pushers you trust.
- Names are upper case: `A-Z`, `0-9` and `_`. Values are up to 32 KiB and may span lines (SSH keys work).

## Only some jobs on some runners

Your admin gives each runner **labels**, for example `linux`, `arm64` or `deploy`. A job with `tags` runs only on a runner that has all of them:

```yaml
deploy:
  image: alpine:3.20
  tags: [deploy]
  script: ./scripts/deploy.sh
```

A job without `tags` runs on any runner. A job whose tags no runner has waits as **pending** until one appears. Ask your admin which labels exist.

## Only on some branches

v0 has no `rules` or `only`: every job runs on every push. Decide in the script instead:

```yaml
deploy:
  stage: deploy
  image: alpine:3.20
  script:
    - |
      if [ "$CI_COMMIT_BRANCH" != "main" ]; then
        echo "not main: nothing to deploy"; exit 0
      fi
    - ./scripts/deploy.sh
```

## The workspace

Each job starts in `/workspace` with the files of the pushed commit. It is a copy of the files, **not a Git clone**:

- there is no `.git`, so `git log`, `git describe` and `git status` fail;
- submodules are empty directories, and Git LFS files are their small pointer files;
- line endings are as committed (`.gitattributes` is not applied);
- the executable bit is kept.

A commit's files may be up to 256 MiB (your admin can change this). Each job gets a fresh container, network and volume, all deleted when it ends. Nothing carries over from one job to the next.

## Keep files from a job (artifacts)

Binaries, reports and other files a job made disappear with its container, unless you list them under `artifacts`:

```yaml
build:
  image: golang:1.26
  script: go build -o bin/ ./...
  artifacts:
    paths: [bin/, "*.xml"]   # a directory takes everything below it
    expire_in: 7d            # default 30d
```

- They are kept only when the script **succeeded**.
- `*` stays within one directory: `*.xml` matches `report.xml`, not `test/report.xml` (write `test/*.xml`).
- The job page offers them as one download, `artifacts.tar.gz`, until they expire.
- If nothing matched, the log says so and the job still passes.
- If they are larger than your instance's limit (10 MiB by default, compressed), the job fails with the reason in the log.
- Later jobs don't get them yet: each job starts from the commit's files.

## When a job fails

| Shown as | What happened | What to do |
|---|---|---|
| script failure, exit code *n* | a command in `script` exited non-zero | read the log: the last command before the error |
| timeout | the job ran longer than its `timeout` (default `1h`) | make it faster, or raise `timeout` (`10s` to `1d`) |
| image pull failure | the runner could not pull `image` | check the name and tag; the image must be public |
| runner lost | the runner stopped reporting for a minute (it crashed or lost its network) | retry the job |
| runner system failure | something outside your script broke: the runner couldn't get your commit's files, or couldn't start the container | the log says which. Retry once; if it fails again, tell your admin |

**Logs** stop at 4 MiB, with a notice line. A job that prints more keeps running; only the log is cut. Print less, or write details to files.

**Retry** a failed job from its page: it runs again as a new attempt in the same pipeline, and the jobs it had skipped continue after it. Both attempts keep their logs. **Retry the pipeline** to run the whole file again, read again at that commit. **Cancel** stops every unfinished job; running ones stop within about 15 seconds.

## Check the file before you push

- **In your editor:** the JSON schema is [`git2-ci.schema.json`](../../app/internal/ciyaml/git2-ci.schema.json). In VS Code with the YAML extension, make this the first line of `.git2-ci.yml`:
  ```yaml
  # yaml-language-server: $schema=https://raw.githubusercontent.com/git2-project/git2-runner/main/app/internal/ciyaml/git2-ci.schema.json
  ```
- **On push:** an invalid file still creates a pipeline. It has no jobs, shows as failed, and its message lists every problem with its line:
  ```
  .git2-ci.yml is invalid: line 4: build.scrpt: unknown key; a job has stage, image, script, variables, tags, timeout, artifacts and cache
  ```

## Not there yet

| Feature | Status |
|---|---|
| artifacts passed to later jobs of the pipeline | not yet: each job starts from the commit's files |
| `cache` (keep files between pipelines) | accepted in the file, not used yet |
| `rules`, `only`, `except`, `needs`, `services`, manual jobs, `include` | rejected with a clear message. Use the script, as in [Only on some branches](#only-on-some-branches) |
| private images, building Docker images in a job | not supported |

Everything not supported is rejected with a message, so nothing is silently ignored. The full list of keys is in [api/ci-yaml.md](../api/ci-yaml.md).

## Questions

**I pushed, and no pipeline appeared.** Is `.git2-ci.yml` at the root of the commit you pushed, with exactly that name? A deleted branch starts nothing. If it still doesn't appear, ask your admin: [Running CI → Troubleshooting](running-ci.md#troubleshooting).

**My job is pending and never starts.** No online runner has all of the job's `tags`, or all runners are busy or paused. Remove the tags to check, or ask your admin.

**It works on my machine.** The job runs in a clean container from `image`, as the image's user, with only your commit's files. Run the same image locally to reproduce it: `docker run --rm -it -v "$PWD":/workspace -w /workspace <image> sh`.
