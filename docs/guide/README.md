# CI in git2: guides

How to use and run git2's CI, written for people. The other lanes and their coding agents build from the reference in [../api/](../api/README.md); these guides link to it for the details.

| You want to | Read |
|---|---|
| run your tests on every push | [Using CI](using-ci.md) |
| copy a working `.git2-ci.yml` | [examples/](examples/): Go, Node.js, Python, a deploy with a secret, and the smallest pipeline |
| turn CI on for an instance, add build hosts, back up and restore | [Running CI](running-ci.md) |
| look up every key of `.git2-ci.yml` | [api/ci-yaml.md](../api/ci-yaml.md) |
| look up every setting of ci-svc | [api/config.md](../api/config.md) |

Every file in `examples/` is parsed by a test (`app/internal/ciyaml/examples_test.go`), exactly as ci-svc parses a pushed `.git2-ci.yml`, so the examples always work.

**For Dash's user guide (Bilge):** link to or copy these pages; they describe what a git2 user sees. The places that depend on screens still being built say so: the pipeline pages and repository secrets in Dash (git2#35), and the runners and instance secrets in the console (git2#36).
