# This fork

[maximhq/bifrost](https://github.com/maximhq/bifrost) plus a few commits, deployed to
bifrost01.adiskandar.com by pushing `dev` ([DOKPLOY.md](DOKPLOY.md)).

## What is different

Each row is one commit on top of upstream (`git log --oneline upstream/dev..dev`).

| Commit | What it adds | Drop it when |
|---|---|---|
| `fork: update script and notes` | `fork/update.sh` and this file | never |
| `fork(deploy)` | `push-dokploy.yml`, `Dockerfile.dokploy`, `DOKPLOY.md` | never |
| `fork(providers)` | Alibaba, Kimi and Zhipu (GLM) providers, each with an OpenAI-compatible and an Anthropic-compatible mount | upstream merges [the providers pull request](https://github.com/maximhq/bifrost/pull/6054) |
| `fork(deepseek)` | the caller's reasoning controls reach DeepSeek on both APIs, `ultra` included | upstream forwards effort on DeepSeek's Anthropic mount and accepts `ultra` |
| `fork(logstore)` | no startup `VACUUM` of a `logs.db` over 2 GiB | upstream stops rewriting large databases at boot |

Behaviour worth knowing:

- GLM-5.2 and later accept `max`. GLM-5.3 and later are clamped to `max`/`high`/`low` on every
  OpenAI-compatible mount.
- On Alibaba's Anthropic mount, `output_config.effort` is clamped per model family
  (`clampAlibabaMountEffortForModel`) and sent without a `thinking` field.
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
A build that fails to boot leaves the instance down until you roll back ([DOKPLOY.md](DOKPLOY.md)).

## Keeping rebases easy

- Put new fork code in a `fork*.go` file and leave only the call in the upstream file. Its tests go
  in the matching `fork*_test.go`.
- Do not add to the end of an upstream file: upstream appends there too.
- In `provider-harness.json`, add folders next to folder 58 (Alibaba).
- Leave upstream changelogs alone; note changes here.
- Keep one commit per row above. A fix can land as an ordinary commit on `dev`; fold it in before
  the next update with `git commit --fixup <commit>` and `git rebase --autosquash <upstream commit>`.

## Must not be lost

`framework/logstore/sqlite.go` skips the `VACUUM` for large databases. Without that guard, booting
rewrites the whole `logs.db` on a disk the server shares with other apps. `fork/update.sh` refuses
to ship a build without it; do not deploy a ref that lacks it by hand.
