# Bifrost → Dokploy Deployment (bifrost01.adiskandar.com)

Personal deployment pipeline for this fork. Ships the working tree to the
Dokploy-hosted production instance. Not part of upstream Bifrost docs. What the
fork changes and how to update it: [FORK.md](FORK.md).

## Architecture

```
push to fork dev (or manual dispatch)
  → GitHub Actions: push-dokploy.yml
    → build linux/amd64 base from transports/Dockerfile.local
      (go-workspace build = actual working-tree code; the plain Dockerfile
      resolves PUBLISHED module versions and silently ships stale code on
      branches ahead of releases — never use it for this)
    → overlay transports/Dockerfile.dokploy
      (nodejs + claude-code@2.1.207 + su-exec privilege drop, replicating
      the old Dokploy dockerfile_inline)
    → docker save | gzip | ssh → server runs forced command:
      gunzip | docker load → retag :incoming → :latest →
      docker compose -p bifrost01-compose-2wbogg up -d --wait → health check
```

No registry. The server is the image store (`bifrost-dokploy:latest`).

## Deploying

- **Auto**: push to `dev` on `is911/bifrost`. A push that changes only root
  `*.md` files, `docs/` or `fork/` does not deploy.
- **Upstream updates**: `fork/update.sh`, then `fork/update.sh ship`, which
  backs up the config database and the running image before it pushes.
- **Manual (any branch)**:
  ```bash
  gh workflow run push-dokploy.yml -R is911/bifrost --ref <branch> -f ref=<branch>
  ```
  The branch must contain both `.github/workflows/push-dokploy.yml` and
  `transports/Dockerfile.dokploy`.

Runs take ~3-12 min. The container is replaced in place, so requests in flight
fail and clients can see a gap. A failed health check fails the run; deploy
status lands in the job summary.

## Server-side facts

| What | Where |
|---|---|
| SSH alias (this Mac) | `dokploy` → root@dokploy.adiskandar.com |
| Compose project | `bifrost01-compose-2wbogg` |
| Compose dir | `/etc/dokploy/compose/bifrost01-compose-2wbogg/code/` |
| Compose source of truth | Dokploy postgres, `compose` row `sDWl2c2BIDoQ5mDxevd1p` — UI deploys regenerate the on-disk file from the DB; edit the DB (or UI), not just the file |
| CI deploy key | `gh-actions-bifrost-dokploy` in `/root/.ssh/authorized_keys`, `restrict,command="..."` — can only run the deploy sequence |
| Data volumes | `.../bifrost01-compose-2wbogg/{data,claude-config}` |
| Secrets (GitHub) | `DOKPLOY_SSH_KEY`, `DOKPLOY_KNOWN_HOSTS` |

## Trial boot before shipping an upgrade

`ship` does not show that the new build starts against your data, and one that fails to boot leaves
the instance down. Boot it on the server first, beside the live container, with no network.

1. Build from a clean export and take the binary out. The dashboard build needs more memory here
   than Node's default: add `ENV NODE_OPTIONS=--max-old-space-size=4096` above
   `RUN npm run build-enterprise` in the export's `Dockerfile.local`, never in the repository's.
   ```bash
   T=$(mktemp -d) && mkdir $T/src $T/out && git archive HEAD | tar -x -C $T/src
   docker buildx build --platform linux/amd64 -f $T/src/transports/Dockerfile.local --load -t bifrost-trial $T/src
   cid=$(docker create --platform linux/amd64 bifrost-trial)
   docker cp $cid:/app/main $T/out/ && docker cp $cid:/app/docker-entrypoint.sh $T/out/ && docker rm $cid
   ```
2. Send it with the data script and prepare a throwaway data directory. Never copy `logs.db` itself.
   ```bash
   ssh dokploy 'umask 077; mkdir -p /root/bifrost-trial/data'
   scp -C fork/trialdata.py $T/out/main $T/out/docker-entrypoint.sh dokploy:/root/bifrost-trial/
   ssh dokploy 'cd /root/bifrost-trial &&
     python3 -I trialdata.py prepare /etc/dokploy/compose/bifrost01-compose-2wbogg/data data &&
     cp -a data data.before && chown -R 1000:0 data && chmod 755 main docker-entrypoint.sh'
   ```
3. Run it on the current image with the new binary mounted:
   ```bash
   ssh dokploy 'cd /root/bifrost-trial &&
     docker inspect bifrost01-compose-2wbogg-bifrost-1 --format "{{range .Config.Env}}{{println .}}{{end}}" |
       grep -E "^(LOG_STYLE|LOG_LEVEL|GOGC|GOMEMLIMIT|DISABLE_AUTOUPDATER|APP_PORT|APP_HOST|APP_DIR)=" >env &&
     docker run -d --name bifrost-trial --network none --user root --memory 1536m --cpus 2 --env-file env \
       -v $PWD/data:/app/data -v $PWD/main:/app/main:ro \
       -v $PWD/docker-entrypoint.sh:/app/docker-entrypoint.sh:ro bifrost-dokploy:latest &&
     sleep 30 && docker exec bifrost-trial wget -qO- http://127.0.0.1:8080/health'
   ```
4. Pass: healthy, `docker logs bifrost-trial` shows nothing worse than network errors (expected with
   no network; redact before sharing), and the comparison loses nothing. The `sidekiq` job table
   pruning old finished jobs is normal.
   ```bash
   ssh dokploy 'cd /root/bifrost-trial && python3 -I trialdata.py compare data.before data'
   ```
5. Remove it all; the directory holds your provider keys.
   ```bash
   ssh dokploy 'docker rm -f bifrost-trial && rm -rf /root/bifrost-trial'
   ```

## Rollback

`fork/update.sh ship` tags the image that was running as
`bifrost-dokploy:rollback-fork-<stamp>`. To put it back:

```bash
ssh dokploy 'docker tag bifrost-dokploy:rollback-fork-<stamp> bifrost-dokploy:latest &&
  cd /etc/dokploy/compose/bifrost01-compose-2wbogg/code &&
  docker compose -p bifrost01-compose-2wbogg up -d --no-build --wait bifrost'
```

The older image then runs on the newer database. If it misbehaves, stop the
container, copy `data/config.db.bak-fork-<stamp>` over `data/config.db`, remove
`config.db-wal` and `config.db-shm`, and start it again.

To redeploy an older commit instead: `gh workflow run ... -f ref=<sha>`
(rebuilds from cache). Never one without the `logs.db` guard (FORK.md).

Last resort, back to the stock image: restore
`dokploy:/root/bifrost01-compose-backup-20260825.yml` (the
`maximhq/bifrost:latest` + dockerfile_inline setup) into the Dokploy DB row
(dollar-quoted SQL via psql) and the on-disk file, then
`docker compose -p bifrost01-compose-2wbogg up -d --wait`.

## Gotchas learned

- **Runs stuck `queued` with zero jobs** = Actions disabled on the repo
  (`gh api repos/is911/bifrost/actions/permissions`). Enable with
  `-F enabled=true -F allowed_actions=all`. Happened 2026-08-25.
- Dispatch `--ref X` + `-f ref=X`: the input default is `dev`; forgetting
  `-f ref` builds dev code from a feature-branch workflow ref.
- Upstream's CI workflows only add cancelled and failed runs here.
  `fork/update.sh workflows` disables every workflow but the deploy.
- Dokploy UI "deploy" runs compose from the DB copy; the disk file is
  disposable.
