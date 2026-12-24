# This fork

[maximhq/bifrost](https://github.com/maximhq/bifrost) plus a few commits, deployed to
bifrost01.adiskandar.com by pushing `dev` ([DOKPLOY.md](DOKPLOY.md)).

## What is different

Each row is one commit on top of upstream (`git log --oneline upstream/dev..dev`).

| Commit | What it adds | Drop it when |
|---|---|---|
| `fork: update script and notes` | `fork/`, this file, the fork section of `AGENTS.md` | never |
| `fork(deploy)` | `push-dokploy.yml`, `Dockerfile.dokploy`, `DOKPLOY.md`, a note in the `Makefile` | never |
| `feat(providers)` | Alibaba, Kimi and Zhipu (GLM) providers, each with an OpenAI-compatible and an Anthropic-compatible mount | upstream merges [#6054](https://github.com/maximhq/bifrost/pull/6054) |
| `fix(deepseek)` | the caller's reasoning controls reach DeepSeek on both APIs, `ultra` included | upstream does the same |
| `fork(kimi)` | `kimi` is not a built-in provider here | production no longer has a custom `kimi` provider (below) |
| `fork(logstore)` | no startup `VACUUM` of a `logs.db` over 2 GiB | upstream stops rewriting large databases at boot |
| `fork(zto)` | [Zto ChatGPT plan passthrough](fork/zto-chatgpt.md) with virtual keys and usage telemetry | upstream supports this plan flow and Zto can use its route |

To tell whether upstream has made a commit obsolete, run that commit's behaviour tests on
untouched upstream.

Production has its own **custom** provider named `kimi`, and Bifrost refuses to save a custom
provider under a built-in name. `fork(kimi)` keeps the name free, and stays even after #6054 is
merged. To drop it, first save that provider without its `custom_provider_config`: that converts it
into the built-in provider, keeping its keys. Check its base URL afterwards.

Behaviour worth knowing:

- GLM-5.2 and later accept `max`. GLM-5.3 and later are clamped to `max`/`high`/`low` on every
  OpenAI-compatible mount.
- On Alibaba's Anthropic mount, `output_config.effort` is clamped per model family
  (`clampAlibabaMountEffortForModel`) and travels without a `thinking` field, except an explicit
  `disabled`. Raw passthrough bodies reach that mount only through a custom `anthropic`-type
  provider; the built-in `alibaba` provider converts them.
- Provider pages: `docs/providers/supported-providers/{alibaba,kimi,zhipu}.mdx`.

## Updating to a newer upstream

```bash
fork/update.sh            # newest upstream release that contains what you run now
fork/update.sh dev        # upstream's development branch
fork/update.sh v2.10.0    # one particular release
fork/update.sh ship       # back up the server, replace dev, watch the deploy
```

The first three rebase onto a new `update/...` branch, build and test, and push nothing. On a
conflict: resolve it, `git add`, `git rebase --continue`, then `fork/update.sh check`. Git
remembers the resolution for next time.

The script refuses a ref that lacks database migrations the running build has already applied.
A build that fails to boot leaves the instance down until you roll back, so
[trial-boot it](DOKPLOY.md#trial-boot-before-shipping-an-upgrade) before `ship`.

## The upstream pull request

[#6054](https://github.com/maximhq/bifrost/pull/6054) is `feat(providers)` and `fix(deepseek)` on
top of upstream `dev`, plus one commit with the `changelog.md` entries upstream asks for. `dev` is
the source: make review changes there (fixup, then autosquash) and rebuild the branch, which also
picks up newer upstream:

```bash
git fetch upstream dev && git fetch origin feat/alibaba-kimi-zhipu-providers
notes=$(git rev-parse origin/feat/alibaba-kimi-zhipu-providers)   # the changelog commit
git switch -C feat/alibaba-kimi-zhipu-providers upstream/dev
git cherry-pick "$(git log -1 --format=%H --grep='^feat(providers)' upstream/dev..dev)" \
  "$(git log -1 --format=%H --grep='^fix(deepseek)' upstream/dev..dev)" "$notes"
git push --force-with-lease origin feat/alibaba-kimi-zhipu-providers
git switch dev
```

If the changelog commit conflicts, keep both sides' lines.

## Keeping rebases easy

- Put new code in its own file and leave only the call in the upstream file. Its tests go in the
  matching `_test.go`.
- Do not add to the end of an upstream file: upstream appends there too.
- In `provider-harness.json`, add folders just before folder 58 (Alibaba). The DeepSeek commit's
  folder follows it, so one added after it conflicts when folded into the providers commit.
- Leave upstream changelogs alone on `dev`; note changes here.
- Keep one commit per row above. A fix can land as an ordinary commit on `dev`; fold it in before
  the next update with `git commit --fixup <commit>` and `git rebase --autosquash <upstream commit>`.

## Must not be lost

`framework/logstore/sqlite.go` skips the `VACUUM` for large databases. Without that guard, booting
rewrites the whole `logs.db` on a disk the server shares with other apps. `fork/update.sh` refuses
to ship a build without it; do not deploy a ref that lacks it by hand.

The `fork(zto)` route admits a virtual-key host override only for `GET /v1/models` and
`POST /v1/responses` to its fixed `https://api.openai.com` destination, through the call to
`ztoPlanDestination` in `core/passthroughdefault.go`. Transport tests can still pass without
reaching that core admission check. `fork/update.sh` refuses to ship when the call, helper,
fixed host or `TestZtoPlanDestination` is missing, and its check runs that core test; do not
deploy a ref that lacks it by hand.
