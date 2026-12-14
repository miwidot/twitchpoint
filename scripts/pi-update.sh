#!/usr/bin/env bash
# pi-update.sh: update the Twitchpoint binary on the Raspberry Pi from the fork.
#
# Run ON THE PI, as the user that owns the service (not with sudo):
#
#   bash ~/twitchpoint-src/scripts/pi-update.sh               # pull fork main, build, deploy
#   bash ~/twitchpoint-src/scripts/pi-update.sh --upstream    # also merge the latest upstream release first
#
# Steps: pull the fork's main, (optionally) merge upstream, run the tests,
# build, back up the current binary, stop/swap/start the service, then check
# that /api/streamdeck answers with the new version. If it doesn't within
# HEALTH_TIMEOUT seconds, the old binary is put back automatically.
#
# Options:
#   --upstream    fetch miwidot/twitchpoint and merge its newest release tag
#                 into local main. Aborts on any conflict. Never pushes.
#   --skip-tests  don't run `go test ./...` before building
#   --force       deploy even if this commit is already deployed
#
# Override paths with env vars: SRC, BIN, SERVICE, GO, CONFIG, URL, HEALTH_TIMEOUT.

set -euo pipefail

# Bash reads a script as it runs, and `git pull` below may rewrite this very
# file. Run from a private copy so an update to the script can't corrupt
# the run that pulled it.
if [ -z "${PI_UPDATE_COPY:-}" ]; then
  tmp="$(mktemp /tmp/pi-update.XXXXXX.sh)"
  cp "$0" "$tmp"
  PI_UPDATE_COPY="$tmp" exec bash "$tmp" "$@"
fi
trap 'rm -f "$PI_UPDATE_COPY"' EXIT

SRC="${SRC:-$HOME/twitchpoint-src}"
BIN="${BIN:-$HOME/twitchpoint-linux-arm64}"
SERVICE="${SERVICE:-twitchpoint}"
GO="${GO:-/usr/local/go/bin/go}"
CONFIG="${CONFIG:-$HOME/config.json}"
URL="${URL:-}"   # default: worked out from web_bind/web_port in $CONFIG
HEALTH_TIMEOUT="${HEALTH_TIMEOUT:-90}"
UPSTREAM_URL="https://github.com/miwidot/twitchpoint.git"
KEEP_BACKUPS=5
STAMP_FILE="$HOME/.twitchpoint-deployed-commit"

DO_UPSTREAM=0
SKIP_TESTS=0
FORCE=0
for arg in "$@"; do
  case "$arg" in
    --upstream) DO_UPSTREAM=1 ;;
    --skip-tests) SKIP_TESTS=1 ;;
    --force) FORCE=1 ;;
    -h|--help) sed -n '2,21p' "$0"; exit 0 ;;
    *) echo "Unknown option: $arg (try --help)" >&2; exit 2 ;;
  esac
done

say()  { printf '\n==> %s\n' "$*"; }
die()  { printf '\nERROR: %s\n' "$*" >&2; exit 1; }

# ---- Am I on the right machine? -------------------------------------------
[ "$(uname -s)" = "Linux" ] || die "This is not the Pi (not Linux). SSH into the Pi first: ssh twitch0710@192.168.68.76"
[ "$(uname -m)" = "aarch64" ] || die "This is not the Pi (arch $(uname -m), expected aarch64). SSH into the Pi first."
[ "$(id -u)" -ne 0 ] || die "Don't run this with sudo. Run it as your normal user; it calls sudo itself."
systemctl cat "$SERVICE" >/dev/null 2>&1 || die "systemd service '$SERVICE' not found on this machine."
[ -x "$GO" ] || die "Go not found at $GO."
[ -d "$SRC/.git" ] || die "No git clone at $SRC."
[ -f "$BIN" ] || die "Current binary $BIN not found."
command -v curl >/dev/null || die "curl is not installed (sudo apt install curl)."

# Health-check URL: the web server listens on web_bind:web_port from config.json
# (on this Pi that's the LAN IP, not 127.0.0.1).
if [ -z "$URL" ]; then
  cfg_val() { [ -f "$CONFIG" ] && grep -o "\"$1\"[[:space:]]*:[[:space:]]*[^,}]*" "$CONFIG" | head -n1 | sed 's/^[^:]*:[[:space:]]*//; s/"//g; s/[[:space:]]*$//'; }
  WEB_BIND="$(cfg_val web_bind || true)"
  WEB_PORT="$(cfg_val web_port || true)"
  case "$WEB_BIND" in ""|0.0.0.0|"::"|"[::]") WEB_BIND=127.0.0.1 ;; esac
  case "$WEB_PORT" in ""|0|*[!0-9]*) WEB_PORT=8080 ;; esac
  URL="http://$WEB_BIND:$WEB_PORT/api/streamdeck"
fi

sudo -v || die "sudo is needed to restart the service."

cd "$SRC"

# ---- Source: pull fork main (and optionally upstream) -----------------------
[ -z "$(git status --porcelain)" ] || die "Uncommitted changes in $SRC. Commit or discard them first (git status)."
[ "$(git rev-parse --abbrev-ref HEAD)" = "main" ] || git checkout main

say "Pulling the fork's main"
if ! git pull --no-rebase --no-edit origin main; then
  git merge --abort 2>/dev/null || true
  die "git pull failed or conflicted. Nothing was deployed."
fi

if [ "$DO_UPSTREAM" -eq 1 ]; then
  git remote get-url upstream >/dev/null 2>&1 || git remote add upstream "$UPSTREAM_URL"
  say "Fetching upstream ($UPSTREAM_URL)"
  git fetch upstream --tags --force
  # Newest stable release tag (vX.Y.Z, no -beta).
  TAG="$(git tag -l 'v*' --sort=-v:refname | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' | head -n1)"
  [ -n "$TAG" ] || die "No upstream release tag found."
  if git merge-base --is-ancestor "$TAG" HEAD; then
    say "Upstream $TAG is already merged"
  else
    say "Merging upstream $TAG into local main"
    # A merge commit needs an author; fall back to a local one if git has none set.
    IDENT=()
    git config user.email >/dev/null || IDENT=(-c user.name="pi-update" -c user.email="pi-update@localhost")
    if ! git "${IDENT[@]}" merge --no-ff --no-edit -m "Merge upstream $TAG" "$TAG"; then
      CONFLICTS="$(git diff --name-only --diff-filter=U || true)"
      git merge --abort 2>/dev/null || true
      [ -n "$CONFLICTS" ] && die "Merging $TAG conflicts with the fork in: $(echo "$CONFLICTS" | tr '\n' ' ')
Aborted. Nothing changed, nothing deployed, nothing pushed. Do this merge by hand (or ask Claude) and open a PR."
      die "Merging $TAG failed (see git output above). Aborted, nothing deployed or pushed."
    fi
    echo "Merged $TAG locally. This is NOT pushed. To publish it to GitHub later: cd $SRC && git push origin main"
  fi
fi

COMMIT="$(git rev-parse --short HEAD)"
if [ "$FORCE" -eq 0 ] && [ -f "$STAMP_FILE" ] && [ "$(cat "$STAMP_FILE")" = "$COMMIT" ]; then
  say "Commit $COMMIT is already deployed. Nothing to do (use --force to redeploy)."
  exit 0
fi

VERSION="$(sed -n 's/^const appVersion = "\(.*\)"/\1/p' cmd/twitchpoint/main.go)"
[ -n "$VERSION" ] || die "Could not read appVersion from cmd/twitchpoint/main.go."

# ---- Test and build ---------------------------------------------------------
if [ "$SKIP_TESTS" -eq 0 ]; then
  say "Running tests (go test ./...)"
  "$GO" test ./... || die "Tests failed. Nothing was deployed."
fi

say "Building v$VERSION ($COMMIT)"
NEW="$BIN.new"
CGO_ENABLED=0 "$GO" build -ldflags="-s -w" -o "$NEW" ./cmd/twitchpoint || die "Build failed. Nothing was deployed."
chmod 755 "$NEW"

# ---- Back up, swap, restart -------------------------------------------------
BACKUP="$BIN.$(date +%Y%m%d-%H%M%S).auto.bak"
say "Backing up current binary to $BACKUP"
cp -p "$BIN" "$BACKUP"

health_ok() {
  local deadline=$((SECONDS + HEALTH_TIMEOUT)) body="" err=""
  while [ "$SECONDS" -lt "$deadline" ]; do
    if systemctl is-active --quiet "$SERVICE"; then
      if body="$(curl -fsS -m 5 "$URL" 2>&1)"; then
        if printf '%s' "$body" | grep -q "\"version\":\"$1\""; then
          return 0
        fi
        err="answered, but not with version $1: ${body:0:200}"
      else
        err="$body"
      fi
    else
      err="service is not active"
    fi
    sleep 3
  done
  echo "Last health-check result for $URL: $err" >&2
  return 1
}

say "Restarting $SERVICE with the new binary"
sudo systemctl stop "$SERVICE"
mv -f "$NEW" "$BIN"
sudo systemctl start "$SERVICE"

say "Waiting up to ${HEALTH_TIMEOUT}s for $URL to report v$VERSION"
if health_ok "$VERSION"; then
  echo "$COMMIT" > "$STAMP_FILE"
  say "OK: v$VERSION ($COMMIT) is running. Backup: $BACKUP"
  # Keep only the newest $KEEP_BACKUPS automatic backups (your -custom.bak files are never touched).
  ls -1t "$BIN".*.auto.bak 2>/dev/null | tail -n +$((KEEP_BACKUPS + 1)) | xargs -r rm -f --
  exit 0
fi

say "Health check FAILED. Rolling back to $BACKUP"
sudo journalctl -u "$SERVICE" -n 30 --no-pager || true
sudo systemctl stop "$SERVICE"
cp -p "$BACKUP" "$BIN"
sudo systemctl start "$SERVICE"
sleep 5
if systemctl is-active --quiet "$SERVICE"; then
  die "New build was unhealthy; the old binary is back and running. Check the log above."
else
  die "Rollback started but the service is not active. Check: sudo journalctl -u $SERVICE -n 50"
fi
