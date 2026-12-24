#!/usr/bin/env bash
# Keeps this fork current with upstream Bifrost. See FORK.md.
#
#   fork/update.sh [release|dev|<ref>]  rebase the fork's commits onto upstream and check them
#   fork/update.sh check                run the checks again, after resolving conflicts
#   fork/update.sh ship                 back up the server, push this branch to dev (deploys), verify
#   fork/update.sh workflows            disable every GitHub workflow except the deploy
#
# "release", the default, is the newest upstream release that contains what you
# run now. Only "ship" pushes anything. BASE=<sha> overrides the detected base.
set -euo pipefail

DEPLOY_SSH="${DEPLOY_SSH:-dokploy}"
BIFROST_URL="${BIFROST_URL:-https://bifrost01.adiskandar.com}"
DEPLOY_WORKFLOW=.github/workflows/push-dokploy.yml

die() { printf 'fork: %s\n' "$*" >&2; exit 1; }
say() { printf '\n== %s\n' "$*"; }
clean() { [ -z "$(git status --porcelain --untracked-files=no)" ]; }
slug() { git remote get-url origin | sed -E 's#^.*github\.com[:/]##; s#\.git$##'; }
guarded() { grep -q sqliteAutoVacuumMaxBytes framework/logstore/sqlite.go; }
# The ZTO plan route may override the provider host only through the fixed destination
# helper; transport tests alone do not reach that core check.
zto_guarded() {
	grep -Fq 'req.UpstreamURL != "" && !ztoPlanDestination(ctx, req)' core/passthroughdefault.go &&
		grep -Fq 'func ztoPlanDestination(' core/ztoplan.go &&
		grep -Fq 'const ztoPlanUpstreamURL = "https://api.openai.com"' core/ztoplan.go &&
		grep -Fq 'func TestZtoPlanDestination(' core/ztoplan_test.go
}

fetch() {
	git remote get-url upstream >/dev/null 2>&1 || git remote add upstream https://github.com/maximhq/bifrost.git
	git fetch --quiet --no-tags --prune upstream \
		'+refs/heads/dev:refs/remotes/upstream/dev' \
		'+refs/tags/transports/v*:refs/upstream-tags/v*'
	git fetch --quiet --no-tags origin dev
}

# The fork's own commits are the ones on a branch that upstream does not have.
fork_base() { # <branch>
	if [ -n "${BASE:-}" ]; then
		git rev-parse --verify "$BASE^{commit}"
		return
	fi
	local oldest
	oldest="$(git rev-list "$1" --not upstream/dev --glob='refs/upstream-tags/*' | tail -n 1)"
	[ -n "$oldest" ] || die "$1 has no commits beyond upstream"
	git rev-parse --verify "$oldest^"
}

check_fork_commits() { # <base> <branch>
	local others
	[ -z "$(git rev-list --merges "$1..$2")" ] || die "$2 has merge commits above upstream; keep the fork's history linear"
	others="$(git log --format='%h %ce %s' "$1..$2" | awk -v me="$(git config user.email)" '$2 != me')"
	[ -z "$others" ] || die "commits above $(git rev-parse --short "$1") that you did not commit:
$others
If upstream rewrote its history, set BASE=<sha> to the upstream commit your fork sits on."
}

# Ids of the database migrations defined at a ref.
migrations() { # <ref>
	git grep -h -E 'IDs?:[[:space:]]+(\[\]string\{)?"' "$1" -- 'framework/*migration*.go' ':!*_test.go' |
		grep -o -E '"[A-Za-z0-9_]+"' | sort -u
}

resolve() { # <release|dev|vX.Y.Z|ref> <base>
	case "$1" in
	release)
		git for-each-ref --contains "$2" --sort=-version:refname --format='%(refname)' refs/upstream-tags |
			grep -E '/v[0-9]+\.[0-9]+\.[0-9]+$' | head -n 1 || true
		;;
	dev) echo upstream/dev ;;
	v[0-9]*) echo "refs/upstream-tags/$1" ;;
	*) echo "$1" ;;
	esac
}

update() { # <release|dev|ref>
	local want="$1" base ref target label branch missing lacking
	clean || die "commit or stash your changes first"
	say "Fetching upstream"
	fetch
	[ "$(git rev-parse dev)" = "$(git rev-parse origin/dev)" ] || die "dev and origin/dev differ; push or pull first"
	base="$(fork_base dev)"
	check_fork_commits "$base" dev

	ref="$(resolve "$want" "$base")"
	if [ -z "$ref" ]; then
		echo "No upstream release contains what you run now, so there is nothing to do yet."
		echo "To follow upstream's development branch instead: fork/update.sh dev"
		return 0
	fi
	target="$(git rev-parse --verify --quiet "$ref^{commit}")" || die "no such release or ref: $want"
	label="${ref##*/}"
	if [ "$target" = "$base" ]; then
		echo "Already on $label."
		return 0
	fi
	if git merge-base --is-ancestor "$target" "$base"; then
		die "$label is older than what you run now"
	fi
	missing="$(comm -23 <(migrations "$base") <(migrations "$target"))"
	[ -z "$missing" ] || die "$label lacks $(printf '%s\n' "$missing" | wc -l | tr -d ' ') database migrations you have already applied, such as:
$(printf '%s\n' "$missing" | head -n 3)
Deploying it would run older code against a newer database. Wait for a newer release."
	lacking="$(git rev-list --count "$target..$base")"
	[ "$lacking" = 0 ] || echo "Note: $label does not have $lacking upstream commits that you run now."

	branch="update/$label-$(date +%Y%m%d)"
	if git show-ref --verify --quiet "refs/heads/$branch"; then
		die "$branch already exists; finish it, or delete it and run this again"
	fi
	git config rerere.enabled true
	git config rerere.autoupdate true
	say "Rebasing $(git rev-list --count "$base..dev") fork commits onto $label"
	git switch --quiet --create "$branch" dev
	if ! git rebase --onto "$target" "$base"; then
		cat <<EOF

Resolve the conflicts, then:
    git add <files> && git rebase --continue
    fork/update.sh check
To give up instead:
    git rebase --abort && git switch dev && git branch -D $branch
EOF
		exit 1
	fi
	check
}

failures() { sed -n -E 's/^[[:space:]]*--- FAIL: ([^ ]+).*/\1/p' "$1" | sort -u; }

# Tests some packages of one module. Tests that fail on untouched upstream too are
# listed and not counted.
test_packages() { # <base> <module> <package>...
	local base="$1" module="$2" log scratch only fresh
	shift 2
	log="$(mktemp)"
	if (cd "$module" && go test -count=1 -timeout 30m "$@") >"$log" 2>&1; then
		echo "$module: ok ($# packages)"
		return 0
	fi
	only="$(failures "$log" | sed 's#/.*##' | sort -u | paste -s -d '|' -)"
	if [ -z "$only" ] || grep -q -E '\[(build|setup) failed\]' "$log"; then
		tail -n 40 "$log"
		echo "$module: failed; full output in $log"
		return 1
	fi
	scratch="$(mktemp -d)"
	git worktree add --quiet --detach "$scratch/upstream" "$base"
	cp go.work "$scratch/upstream/"
	mkdir -p "$scratch/upstream/transports/bifrost-http/ui"
	touch "$scratch/upstream/transports/bifrost-http/ui/.tmp"
	(
		cd "$scratch/upstream/$module"
		# Packages the fork added do not exist upstream.
		present="$(for pkg in "$@"; do [ ! -d "$pkg" ] || echo "$pkg"; done)"
		[ -z "$present" ] || go test -count=1 -timeout 30m -run "^($only)\$" $present
	) >"$log.upstream" 2>&1 || true
	git worktree remove --force "$scratch/upstream"
	rmdir "$scratch"
	fresh="$(comm -23 <(failures "$log") <(failures "$log.upstream"))"
	if [ -z "$fresh" ]; then
		echo "$module: the only failures are ones untouched upstream has too: ${only//|/ }"
		return 0
	fi
	echo "$module: new failures; full output in $log"
	printf '    %s\n' $fresh
	return 1
}

check() {
	local base module packages log failed=0
	clean || die "finish the rebase and commit before checking"
	base="$(fork_base HEAD)"
	make --no-print-directory setup-workspace >/dev/null
	# The gateway embeds the built dashboard; a placeholder is enough to compile.
	mkdir -p transports/bifrost-http/ui
	[ -n "$(ls -A transports/bifrost-http/ui)" ] || touch transports/bifrost-http/ui/.tmp

	say "Guard against rewriting a large logs.db at startup"
	guarded || die "framework/logstore/sqlite.go lost the guard. Do not deploy this."
	grep -q TestSQLiteAutoVacuum_LargeDatabaseIsLeftAlone framework/logstore/rdb_test.go ||
		die "the guard's test is gone. Do not deploy this."
	(cd framework && go test -count=1 -run '^TestSQLiteAutoVacuum' ./logstore) || die "the guard's test failed. Do not deploy this."

	say "Guard the ZTO plan destination exception"
	zto_guarded || die "core passthrough admission lost the ZTO plan destination check. Do not deploy this."
	(cd core && go test -count=1 -run '^TestZtoPlanDestination$' .) || die "the ZTO plan destination test failed. Do not deploy this."

	say "Build"
	for module in core framework transports; do
		(cd "$module" && go build ./...) || die "$module does not build"
		echo "$module: ok"
	done

	say "Tests of the Go packages the fork changes (the gateway handlers alone take about 10 minutes)"
	for module in core framework transports; do
		packages="$(git diff --name-only --diff-filter=d "$base" HEAD -- "$module/*.go" |
			sed -E "s#^$module#.#; s#/[^/]*\.go\$##" | sort -u)"
		# The fork's entries in config.schema.json are checked by this package's tests.
		if [ "$module" = transports ]; then
			packages="$(printf '%s\n./bifrost-http/lib\n' "$packages" | sed '/^$/d' | sort -u)"
		fi
		[ -n "$packages" ] || continue
		test_packages "$base" "$module" $packages || failed=1
	done

	say "Dashboard"
	if command -v npm >/dev/null; then
		log="$(mktemp)"
		# The build also generates the route tree that the type check needs.
		if (cd ui && npm ci --no-audit --no-fund && npm run --silent i18n:check &&
			npx --no-install vite build && npm run --silent typecheck) >"$log" 2>&1; then
			echo "ui: ok"
		else
			tail -n 30 "$log"
			echo "ui: failed; full output in $log"
			failed=1
		fi
	else
		echo "npm not found; skipped"
	fi

	say "API collections"
	if command -v node >/dev/null; then
		log="$(mktemp)"
		# Among other things, every built-in provider needs its fixtures in these.
		if node tests/e2e/api/collections/collection-scripts.test.mjs >"$log" 2>&1; then
			echo "collections: ok"
		else
			grep -E -A12 '^ *FAIL' "$log" | head -n 30 || true
			echo "collections: failed; full output in $log"
			failed=1
		fi
	else
		echo "node not found; skipped"
	fi

	[ "$failed" = 0 ] || die "checks failed. Nothing was pushed."
	say "Ready"
	git log --oneline "$base..HEAD"
	echo "Nothing has been pushed. To deploy: fork/update.sh ship"
}

ship() {
	local branch old new stamp project repo run live answer
	branch="$(git branch --show-current)"
	case "$branch" in
	update/*) ;;
	*) die "switch to the update/... branch you want to deploy" ;;
	esac
	clean || die "commit your changes first"
	guarded || die "the guard against rewriting a large logs.db is missing. Do not deploy this."
	zto_guarded || die "the ZTO plan destination check is missing. Do not deploy this."
	git fetch --quiet --no-tags origin dev
	old="$(git rev-parse origin/dev)"
	new="$(git rev-parse HEAD)"
	stamp="$(date -u +%Y%m%d-%H%M)"
	project="$(sed -n -E 's/^ *COMPOSE_PROJECT: *//p' "$DEPLOY_WORKFLOW")"
	[ -n "$project" ] || die "no COMPOSE_PROJECT in $DEPLOY_WORKFLOW"
	repo="$(slug)"

	printf 'Replace origin/dev (%s) with %s and deploy it to %s? [y/N] ' "${old:0:9}" "${new:0:9}" "$BIFROST_URL"
	read -r answer
	[ "$answer" = y ] || die "nothing done"

	say "Backing up the server"
	ssh "$DEPLOY_SSH" python3 -I - "$project" "$stamp" <<'PY'
import glob, os, sqlite3, subprocess, sys

project, stamp = sys.argv[1:]
os.umask(0o077)  # the config database holds provider keys
data = f"/etc/dokploy/compose/{project}/data"
backup = f"{data}/config.db.bak-fork-{stamp}"
source = sqlite3.connect(f"file:{data}/config.db?mode=ro", uri=True, timeout=30)
copy = sqlite3.connect(backup)
source.backup(copy)
assert copy.execute("PRAGMA integrity_check").fetchone()[0] == "ok"
copy.close()
subprocess.run(["docker", "tag", "bifrost-dokploy:latest", f"bifrost-dokploy:rollback-fork-{stamp}"], check=True)
print(f"config.db -> {backup}")
print(f"running image -> bifrost-dokploy:rollback-fork-{stamp}")

# Keep the newest three of each, counting only those made here.
for path in sorted(glob.glob(f"{data}/config.db.bak-fork-*"))[:-3]:
    os.remove(path)
listing = subprocess.run(["docker", "images", "--format", "{{.Tag}}", "bifrost-dokploy"],
                         check=True, capture_output=True, text=True).stdout.split()
for tag in sorted(t for t in listing if t.startswith("rollback-fork-"))[:-3]:
    subprocess.run(["docker", "rmi", f"bifrost-dokploy:{tag}"], check=True)
PY

	say "Pushing"
	git push --quiet origin "$old:refs/tags/backup/dev-$stamp"
	git push --force-with-lease="dev:$old" origin "$new:refs/heads/dev"
	git branch --quiet --force dev "$new"
	git switch --quiet dev
	git branch --quiet --delete "$branch"
	workflows

	say "Waiting for the deploy"
	run=""
	for _ in 1 2 3 4 5 6 7 8 9 10 11 12; do
		run="$(gh run list -R "$repo" --workflow "${DEPLOY_WORKFLOW##*/}" --commit "$new" --json databaseId --jq '.[0].databaseId // empty')"
		[ -z "$run" ] || break
		sleep 5
	done
	if [ -z "$run" ]; then
		echo "No deploy started. That is expected when only docs changed; otherwise check the Actions tab."
		return 0
	fi
	gh run watch -R "$repo" "$run" --exit-status --interval 30 || die "the deploy failed: gh run view -R $repo $run --log-failed"
	live="$(curl -fsS -m 30 "$BIFROST_URL/api/version")"
	case "$live" in
	*"-${new:0:7}"*) echo "Live: $live" ;;
	*) die "the deploy finished but $BIFROST_URL reports $live" ;;
	esac
	curl -fsS -m 30 -o /dev/null "$BIFROST_URL/health" || die "$BIFROST_URL/health fails; see DOKPLOY.md to roll back"
	echo "Healthy. Rollback image: bifrost-dokploy:rollback-fork-$stamp (see DOKPLOY.md)"
}

workflows() {
	local repo id path
	repo="$(slug)"
	gh workflow list -R "$repo" --all --limit 200 --json id,path,state \
		--jq ".[] | select(.state == \"active\" and .path != \"$DEPLOY_WORKFLOW\") | \"\(.id) \(.path)\"" |
		while read -r id path; do
			gh workflow disable -R "$repo" "$id" && echo "disabled $path"
		done
}

main() {
	cd "$(git rev-parse --show-toplevel)"
	case "${1:-release}" in
	check) check ;;
	ship) ship ;;
	workflows) workflows ;;
	-h | --help | help) sed -n '2,/^set -/p' "fork/update.sh" | sed '$d; s/^# \{0,1\}//' ;;
	*) update "${1:-release}" ;;
	esac
}

# One line, so that bash has read all of it before running: a rebase replaces this
# file while it executes.
main "$@"; exit
